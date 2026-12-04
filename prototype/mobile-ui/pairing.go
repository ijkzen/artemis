package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/camera"
	"github.com/egoist/mygo/plugins/permissionflow"
	"github.com/egoist/mygo/ui"
)

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func isDigits(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// validatePairURL applies #16 §5's checks before any network call.
func validatePairURL(raw string) (*pairState, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	if u.Scheme != "artemis" && u.Scheme != "artemis-spike" {
		return nil, errors.New("unsupported scheme")
	}
	if u.Host != "pair" && u.Path != "/pair" {
		return nil, errors.New("unsupported link form")
	}
	q := u.Query()
	if q.Get("v") != "1" {
		return nil, fmt.Errorf("unsupported link version %q", q.Get("v"))
	}
	endpoint := q.Get("endpoint")
	eu, err := url.Parse(endpoint)
	if err != nil || eu.Host == "" {
		return nil, errors.New("bad endpoint")
	}
	if eu.Scheme != "https" {
		loop := eu.Hostname() == "127.0.0.1" || eu.Hostname() == "localhost" || eu.Hostname() == "::1"
		if !(eu.Scheme == "http" && loop) {
			return nil, fmt.Errorf("endpoint scheme %q is not https", eu.Scheme)
		}
	}
	if !isDigits(q.Get("code"), 6) {
		return nil, errors.New("pairing code is not six digits")
	}
	if !isHex64(q.Get("fp")) {
		return nil, errors.New("fingerprint is not 64 hex characters")
	}
	if q.Get("pv") != "1" {
		return nil, fmt.Errorf("unsupported protocol major %q", q.Get("pv"))
	}
	return &pairState{
		Raw:      raw,
		Endpoint: endpoint,
		Code:     q.Get("code"),
		FP:       strings.ToLower(q.Get("fp")),
		PV:       q.Get("pv"),
	}, nil
}

func samplePairURL() string {
	v := url.Values{}
	v.Set("v", "1")
	v.Set("endpoint", defaultServerURL())
	v.Set("code", "123456")
	v.Set("fp", spikeFingerprint)
	v.Set("pv", "1")
	return "artemis://pair?" + v.Encode()
}

func (a *app) handlePairURL(raw string, cold bool) {
	p, err := validatePairURL(raw)
	if err != nil {
		a.logNote = "Pairing link rejected: " + err.Error()
		log.Printf("SPIKE pair rejected reason=%q cold=%v", err, cold)
		return
	}
	a.pair = p
	log.Printf("SPIKE pair validated endpoint=%s cold=%v", p.Endpoint, cold)
	a.composerNote = "Pairing link validated"
	go a.probePairing(p)
}

func (a *app) probePairing(p *pairState) {
	m, err := a.probeServer(p.Endpoint)
	a.win.Update(func() {
		if err != nil {
			p.Err = "probe: " + err.Error()
			log.Printf("SPIKE pair probe error=%v", err)
			return
		}
		if !strings.EqualFold(m.Fingerprint, p.FP) {
			p.Err = fmt.Sprintf("tls_mismatch: link %s… ≠ server %s…", p.FP[:12], m.Fingerprint[:min(12, len(m.Fingerprint))])
			log.Printf("SPIKE pair tls_mismatch link=%s server=%s", p.FP, m.Fingerprint)
			return
		}
		if m.Protocol != "1" {
			p.Err = "incompatible: server protocol " + m.Protocol
			return
		}
		p.Meta = m
		log.Printf("SPIKE pair probe ok name=%q version=%s protocol=%s fp=%s", m.Name, m.Version, m.Protocol, m.Fingerprint[:12])
	})
}

func (a *app) confirmPairing(p *pairState) {
	m := p.Meta
	if m == nil {
		return
	}
	go func() {
		id, token, err := a.pairServer(p.Endpoint, p.Code)
		a.win.Update(func() {
			if err != nil {
				p.Err = "pair: " + err.Error()
				log.Printf("SPIKE pair request error=%v", err)
				return
			}
			if id != m.ID {
				p.Err = fmt.Sprintf("server id %q ≠ probed %q", id, m.ID)
				return
			}
			if err := mygo.Secrets.Set("server-token-"+id, []byte(token)); err != nil {
				p.Err = "secrets: " + err.Error()
				log.Printf("SPIKE pair secret error=%v", err)
				return
			}
			if err := a.saveRegistry(registryEntry{
				ID: id, Name: m.Name, Endpoint: p.Endpoint, Link: "direct", TokenKey: "server-token-" + id,
			}); err != nil {
				p.Err = "registry: " + err.Error()
				return
			}
			p.Paired = true
			p.TokenLen = len(token)
			a.servers = append(a.servers, serverEntry{ID: id, Name: m.Name, Link: "direct", Status: "live"})
			a.active = len(a.servers) - 1
			a.composerNote = "Paired with " + m.Name
			log.Printf("SPIKE pair paired id=%s tokenBytes=%d servers=%d", id, len(token), len(a.servers))
		})
	}()
}

func (a *app) startCamera() {
	a.camErr = ""
	status, err := permissionflow.Check(permissionflow.Camera)
	if err == nil && status == permissionflow.Denied {
		a.camErr = "camera permission denied"
		log.Printf("SPIKE camera denied")
		return
	}
	if err == nil && status == permissionflow.NotDetermined {
		st, rerr := permissionflow.Request(context.Background(), permissionflow.Camera)
		log.Printf("SPIKE camera request status=%v err=%v", st, rerr)
		if rerr == nil && st != permissionflow.Granted {
			a.camErr = "camera permission " + st.String()
			return
		}
	}
	cam, err := camera.New(a.win, camera.Options{OnCode: func(code camera.Code) {
		log.Printf("SPIKE qr decoded text=%q", code.Text)
		go func() {
			time.Sleep(80 * time.Millisecond)
			a.win.Update(func() {
				if a.cam != nil {
					a.cam.Destroy()
					a.cam = nil
				}
				a.handlePairURL(code.Text, false)
			})
		}()
	}})
	if err != nil {
		a.camErr = "camera: " + err.Error()
		log.Printf("SPIKE camera error=%v", err)
		return
	}
	a.cam = cam
	log.Printf("SPIKE camera started")
}

func (a *app) stopCamera() {
	if a.cam != nil {
		a.cam.Destroy()
		a.cam = nil
	}
}

func (a *app) pairingView(c *ui.Context) {
	t := c.Theme()
	ui.Scroll(c).Fill().Children(func() {
		ui.Column(c).Gap(10).Padding(16, 16, 16, 16).Children(func() {
			if a.pair == nil {
				ui.Text(c, "Scan a pairing QR").Bold().FontSize(20)
				ui.Text(c, "The camera reads the artemis://pair link shown on the desktop. The server must be reachable directly or through the relay; mobile never starts a local server.").
					TextColor(t.TextMuted).FontSize(13)
				if a.cam != nil {
					ui.WebView(c, a.cam).Height(320).Key("cam-preview")
				}
				if a.camErr != "" {
					ui.Text(c, "Camera unavailable: "+a.camErr).TextColor(ui.Hex("#dc2626")).FontSize(13)
					ui.Text(c, "Open the pairing link on this phone instead:").FontSize(13)
					ui.Text(c, samplePairURL()).FontSize(11).TextColor(t.TextMuted)
				}
				ui.Row(c).Gap(8).Children(func() {
					if a.cam == nil && a.camErr == "" && ui.Button(c, "Start camera").Key("cam-start").Clicked() {
						a.startCamera()
					}
					if a.cam != nil && ui.Button(c, "Stop camera").Key("cam-stop").Clicked() {
						a.stopCamera()
					}
					if a.camErr != "" && ui.Button(c, "Use deep link").Key("cam-deeplink").Clicked() {
						a.handlePairURL(samplePairURL(), false)
					}
					if ui.Button(c, "Paste test payload").Key("pair-sample").Clicked() {
						a.handlePairURL(samplePairURL(), false)
					}
				})
				return
			}
			p := a.pair
			ui.Text(c, "Pair server").Bold().FontSize(20)
			ui.Column(c).Gap(3).Children(func() {
				ui.Textf(c, "endpoint: %s", p.Endpoint).FontSize(12)
				ui.Textf(c, "code: %s · protocol %s", p.Code, p.PV).FontSize(12)
				ui.Textf(c, "fingerprint: %s…", p.FP[:16]).FontSize(12)
			})
			if p.Err != "" {
				ui.Text(c, p.Err).TextColor(ui.Hex("#dc2626")).FontSize(13)
			}
			if p.Meta != nil && !p.Paired {
				ui.Text(c, "Server").Bold()
				ui.Column(c).Gap(2).Padding(10).Background(t.Surface).Radius(8).Children(func() {
					ui.Textf(c, "%s · v%s · protocol %s", p.Meta.Name, p.Meta.Version, p.Meta.Protocol).FontSize(13)
					ui.Textf(c, "fingerprint %s…", p.Meta.Fingerprint[:16]).FontSize(11).TextColor(t.TextMuted)
				})
				if ui.Button(c, "Pair").Key("pair-confirm").Clicked() {
					a.confirmPairing(p)
				}
			}
			if p.Paired {
				ui.Text(c, "Paired").Bold().TextColor(ui.Hex("#16a34a"))
				ui.Textf(c, "token stored in Secrets (%d bytes)", p.TokenLen).FontSize(13)
				ui.Text(c, a.registryNote).FontSize(12).TextColor(t.TextMuted)
				if ui.Button(c, "Done").Key("pair-done").Clicked() {
					a.pair = nil
					a.router.Back()
				}
			}
			if ui.Button(c, "Cancel").Key("pair-cancel").Clicked() {
				a.pair = nil
				a.router.Back()
			}
		})
	})
}
