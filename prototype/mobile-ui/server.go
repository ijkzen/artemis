package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type serverMeta struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Protocol    string `json:"protocol"`
	Fingerprint string `json:"fingerprint"`
}

const spikeFingerprint = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func httpClient() *http.Client {
	return &http.Client{
		Timeout:   8 * time.Second,
		Transport: spikeTransport(),
	}
}

// streamClient has no overall timeout: an SSE response stays open.
func streamClient() *http.Client {
	return &http.Client{Transport: spikeTransport()}
}

func spikeTransport() *http.Transport {
	// PROTOTYPE ONLY: the local spike server is self-signed.
	return &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
}

func (a *app) serverURL() string {
	if a.pair != nil && a.pair.Endpoint != "" && a.pair.Paired {
		return a.pair.Endpoint
	}
	return defaultServerURL()
}

func (a *app) connect() {
	a.mu.Lock()
	if a.cancel != nil {
		close(a.cancel)
		a.cancel = nil
	}
	ch := make(chan struct{})
	a.cancel = ch
	a.mu.Unlock()
	lastID := a.lastID
	go a.runSSE(ch, lastID)
}

func (a *app) disconnect() {
	a.mu.Lock()
	if a.cancel != nil {
		close(a.cancel)
		a.cancel = nil
	}
	a.mu.Unlock()
	a.connected = false
	a.status = "suspended"
}

func (a *app) runSSE(stop chan struct{}, initialID int64) {
	lastID := initialID
	backoff := 500 * time.Millisecond
	for {
		select {
		case <-stop:
			return
		default:
		}
		a.setStatus("connecting")
		err := a.streamOnce(stop, &lastID)
		if err != nil {
			log.Printf("SPIKE sse disconnect err=%q", err)
		}
		select {
		case <-stop:
			return
		default:
		}
		a.win.Update(func() {
			a.connected = false
			a.reconnects++
			a.status = "reconnecting"
		})
		select {
		case <-stop:
			return
		case <-time.After(backoff):
		}
		if backoff < 8*time.Second {
			backoff *= 2
		}
	}
}

func (a *app) streamOnce(stop chan struct{}, lastID *int64) error {
	u := a.serverURL() + "/events"
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if *lastID > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatInt(*lastID, 10))
	}
	resp, err := streamClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	a.win.Update(func() {
		a.connected = true
		a.status = "live"
		a.servers[0].Status = "live"
	})
	log.Printf("SPIKE sse connected lastID=%d", *lastID)
	if a.resumePending {
		a.resumePending = false
		start := a.resumeAt
		after := *lastID
		log.Printf("SPIKE resume connected lastID=%d", after)
		go a.resumeSync(start, after)
	}

	r := bufio.NewReader(resp.Body)
	var data strings.Builder
	var id int64
	for {
		select {
		case <-stop:
			return nil
		default:
		}
		line, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if data.Len() > 0 {
				evID := id
				var ev struct {
					Text string `json:"text"`
				}
				if json.Unmarshal([]byte(data.String()), &ev) != nil {
					data.Reset()
					continue
				}
				text := ev.Text
				a.win.Update(func() {
					if evID > a.lastID {
						a.lastID = evID
						*lastID = evID
					}
					a.events++
					a.streamText += text
					if len(a.streamText) > 8000 {
						a.streamText = a.streamText[len(a.streamText)-8000:]
					}
				})
				data.Reset()
			}
		case strings.HasPrefix(line, ":"):
			// keepalive
		case strings.HasPrefix(line, "id:"):
			id, _ = strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "id:")), 10, 64)
		case strings.HasPrefix(line, "data:"):
			data.WriteString(strings.TrimPrefix(line, "data:"))
		}
	}
}

func (a *app) resumeSync(start time.Time, after int64) {
	var r struct {
		Current int64 `json:"current"`
		Missed  int64 `json:"missed"`
	}
	u := fmt.Sprintf("%s/sync?after=%d", a.serverURL(), after)
	resp, err := httpClient().Get(u)
	if err != nil {
		log.Printf("SPIKE resume sync failed err=%q", err)
		return
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		log.Printf("SPIKE resume sync decode err=%q", err)
		return
	}
	ms := time.Since(start).Milliseconds()
	a.win.Update(func() {
		if r.Current > a.lastID {
			a.lastID = r.Current
		}
		a.syncNote = fmt.Sprintf("resumed in %d ms · missed %d events", ms, r.Missed)
	})
	log.Printf("SPIKE resume synced missed=%d ms=%d current=%d", r.Missed, ms, r.Current)
}

func (a *app) setStatus(s string) {
	if a.win == nil {
		return
	}
	a.win.Update(func() { a.status = s })
}

// ---------------- pairing / approvals / uploads ----------------

func (a *app) probeServer(endpoint string) (*serverMeta, error) {
	resp, err := httpClient().Get(endpoint + "/meta")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("meta status %d", resp.StatusCode)
	}
	var m serverMeta
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

func (a *app) pairServer(endpoint, code string) (string, string, error) {
	b, _ := json.Marshal(map[string]string{"code": code})
	resp, err := httpClient().Post(endpoint+"/pair", "application/json", bytes.NewReader(b))
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("pair status %d", resp.StatusCode)
	}
	var r struct {
		ServerID    string `json:"server_id"`
		Token       string `json:"token"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return "", "", err
	}
	return r.ServerID, r.Token, nil
}

func (a *app) createApproval(ap *approval) {
	b, _ := json.Marshal(ap)
	go func() {
		resp, err := httpClient().Post(a.serverURL()+"/approvals", "application/json", bytes.NewReader(b))
		if err != nil {
			log.Printf("SPIKE approval create failed err=%q", err)
			return
		}
		resp.Body.Close()
	}()
}

// replyApproval posts a decision; a second device gets 409 already_replied.
func (a *app) replyApproval(id, decision, device string) (int, string, error) {
	b, _ := json.Marshal(map[string]string{"decision": decision, "device": device})
	resp, err := httpClient().Post(a.serverURL()+"/approvals/"+url.PathEscape(id)+"/reply", "application/json", bytes.NewReader(b))
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	var r struct {
		Winner string `json:"winner"`
		Code   string `json:"code"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&r)
	return resp.StatusCode, r.Winner, nil
}

type progressReader struct {
	r     io.Reader
	total int64
	sent  int64
	fn    func(float64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.sent += int64(n)
	if p.total > 0 {
		p.fn(float64(p.sent) / float64(p.total))
	}
	return n, err
}

func (a *app) uploadFile(path string) {
	f, err := os.Open(path)
	if err != nil {
		a.win.Update(func() { a.uploadNote = "open: " + err.Error() })
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		a.win.Update(func() { a.uploadNote = "stat: " + err.Error() })
		return
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filepath.Base(path))
	if err != nil {
		a.win.Update(func() { a.uploadNote = "multipart: " + err.Error() })
		return
	}
	if _, err := io.Copy(part, f); err != nil {
		a.win.Update(func() { a.uploadNote = "copy: " + err.Error() })
		return
	}
	mw.Close()
	start := time.Now()
	pr := &progressReader{r: bytes.NewReader(body.Bytes()), total: int64(body.Len()), fn: func(p float64) {
		a.win.Update(func() { a.uploadPct = p })
	}}
	req, err := http.NewRequest(http.MethodPost, a.serverURL()+"/upload", pr)
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.ContentLength = int64(body.Len())
	resp, err := httpClient().Do(req)
	if err != nil {
		a.win.Update(func() { a.uploadNote = "upload: " + err.Error() })
		return
	}
	defer resp.Body.Close()
	a.win.Update(func() {
		a.uploadPct = 1
		a.uploadNote = fmt.Sprintf("uploaded %s · %d bytes · %d ms", filepath.Base(path), fi.Size(), time.Since(start).Milliseconds())
	})
	log.Printf("SPIKE upload file=%s bytes=%d ms=%d", filepath.Base(path), fi.Size(), time.Since(start).Milliseconds())
}

// bundledTestFile writes a file to upload without a picker.
func (a *app) bundledTestFile() (string, error) {
	p := filepath.Join(a.userDataDir(), "spike-upload.bin")
	b := make([]byte, 1<<20)
	for i := range b {
		b[i] = byte(i * 7)
	}
	return p, os.WriteFile(p, b, 0o600)
}
