package clientcore

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
	"golang.org/x/crypto/ssh"
)

//go:embed ssh_bootstrap.sh
var sshBootstrapScript string

type hostKeyChangedError struct {
	OldFingerprint string
	NewFingerprint string
}

func (e *hostKeyChangedError) Error() string { return "ssh host key changed" }

var errSSHHostKeyRejected = errors.New("ssh host key rejected by user")

type sshConn struct {
	client       *ssh.Client
	extraClients []*ssh.Client // jump-hop SSH clients kept open for tunnel channels
	once         sync.Once
}

func (c *sshConn) Close() {
	if c == nil {
		return
	}
	c.once.Do(func() {
		if c.client != nil {
			_ = c.client.Close()
		}
		for i := len(c.extraClients) - 1; i >= 0; i-- {
			_ = c.extraClients[i].Close()
		}
	})
}

func (t *SSHTask) setActiveSSH(c *sshConn) {
	t.mu.Lock()
	t.activeSSH = c
	t.mu.Unlock()
}

func (t *SSHTask) closeActiveSSH() {
	t.mu.Lock()
	c := t.activeSSH
	t.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func (t *SSHTask) dialSSH(ctx context.Context, spec SSHConnectSpec) (*sshConn, error) {
	var signer ssh.Signer
	if spec.AuthMode == SSHAuthKey {
		s, err := parseSSHSigner(spec.PrivateKeyPEM, spec.KeyPassphrase)
		if err != nil {
			return nil, err
		}
		signer = s
	}
	targetAddr := net.JoinHostPort(strings.ToLower(spec.Host), strconv.Itoa(spec.Port))
	var targetAuth []ssh.AuthMethod
	if spec.AuthMode == SSHAuthKey {
		targetAuth = append(targetAuth, ssh.PublicKeys(signer))
	} else {
		targetAuth = append(targetAuth, ssh.Password(spec.Password))
	}
	targetCfg := t.buildSSHClientConfig(ctx, targetAddr, spec.User, targetAuth, spec.Password)

	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	var (
		extras []*ssh.Client
		prev   *ssh.Client
	)
	closeExtras := func() {
		for i := len(extras) - 1; i >= 0; i-- {
			_ = extras[i].Close()
		}
	}

	// Dial ProxyJump chain: client -> hop1 -> hop2 -> ... -> target SSH server.
	for _, hop := range spec.JumpHops {
		hopAddr := net.JoinHostPort(strings.ToLower(hop.Host), strconv.Itoa(hop.Port))
		hopUser := hop.User
		if hopUser == "" {
			hopUser = spec.User
		}
		var hopAuth []ssh.AuthMethod
		hopPassword := ""
		if hop.IdentityFile != "" {
			pem, rerr := readLocalIdentityFile(hop.IdentityFile)
			if rerr != nil {
				closeExtras()
				return nil, &SSHError{Kind: SSHErrInvalidSpec, Detail: "private_key"}
			}
			t.recordSecret(pem)
			hs, serr := parseSSHSigner(pem, spec.KeyPassphrase)
			if serr != nil {
				closeExtras()
				return nil, serr
			}
			hopAuth = append(hopAuth, ssh.PublicKeys(hs))
		} else if spec.Password != "" {
			hopPassword = spec.Password
			hopAuth = append(hopAuth, ssh.Password(spec.Password))
		}
		hopCfg := t.buildSSHClientConfig(ctx, hopAddr, hopUser, hopAuth, hopPassword)

		var rawHop net.Conn
		var derr error
		if prev == nil {
			rawHop, derr = dialer.DialContext(ctx, "tcp", hopAddr)
		} else {
			rawHop, derr = prev.DialContext(ctx, "tcp", hopAddr)
		}
		if derr != nil {
			closeExtras()
			return nil, classifySSHDialError(ctx, derr)
		}
		hc, herr := sshHandshakeContext(ctx, rawHop, hopAddr, hopCfg)
		if herr != nil {
			closeExtras()
			return nil, classifySSHDialError(ctx, herr)
		}
		extras = append(extras, hc)
		prev = hc
	}

	var rawTarget net.Conn
	var err error
	if prev == nil {
		rawTarget, err = dialer.DialContext(ctx, "tcp", targetAddr)
	} else {
		rawTarget, err = prev.DialContext(ctx, "tcp", targetAddr)
	}
	if err != nil {
		closeExtras()
		return nil, classifySSHDialError(ctx, err)
	}
	client, err := sshHandshakeContext(ctx, rawTarget, targetAddr, targetCfg)
	if err != nil {
		closeExtras()
		return nil, classifySSHDialError(ctx, err)
	}
	conn := &sshConn{client: client, extraClients: extras}
	t.setActiveSSH(conn)
	return conn, nil
}

func (t *SSHTask) buildSSHClientConfig(ctx context.Context, addr, user string, auth []ssh.AuthMethod, password string) *ssh.ClientConfig {
	var autoPasswordUsed bool
	keyboardRounds := 0
	methods := append([]ssh.AuthMethod(nil), auth...)
	methods = append(methods, ssh.KeyboardInteractive(
		func(name, instruction string, questions []string, echos []bool) ([]string, error) {
			if len(questions) == 1 && !echos[0] && strings.Contains(strings.ToLower(questions[0]), "password") &&
				password != "" && !autoPasswordUsed {
				autoPasswordUsed = true
				return []string{password}, nil
			}
			keyboardRounds++
			if keyboardRounds > 4 || len(questions) == 0 || len(questions) > 8 {
				return nil, errors.New("too many SSH challenge rounds")
			}
			p := SSHKeyboardPromptInfo{
				Name:        redactSSHText(name, t.secretSnapshot()),
				Instruction: redactSSHText(instruction, t.secretSnapshot()),
			}
			for i := range questions {
				p.Questions = append(p.Questions, SSHKeyboardQuestion{
					Prompt: redactSSHText(questions[i], t.secretSnapshot()),
					Echo:   echos[i],
				})
			}
			return t.askKeyboard(ctx, p)
		}))
	return &ssh.ClientConfig{
		User:            user,
		Auth:            methods,
		Timeout:         15 * time.Second,
		ClientVersion:   "SSH-2.0-ArtemisBootstrap",
		BannerCallback:  func(string) error { return nil },
		HostKeyCallback: t.hostKeyCallbackForAddr(ctx, addr),
	}
}

func (t *SSHTask) hostKeyCallbackForAddr(ctx context.Context, addr string) ssh.HostKeyCallback {
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		if t.opts.KnownHosts == nil {
			return errors.New("ssh known_hosts store is not configured")
		}
		pubBlob := key.Marshal()
		storedType, storedBlob, ok, err := t.opts.KnownHosts.Get(addr)
		if err != nil {
			return fmt.Errorf("read SSH known_hosts: %w", err)
		}
		if ok {
			if storedType == key.Type() && equalHostKeyBlob(storedBlob, pubBlob) {
				return nil
			}
			oldFP := "unknown"
			if oldKey := mustParsePublicKey(storedBlob); oldKey != nil {
				oldFP = ssh.FingerprintSHA256(oldKey)
			}
			return &hostKeyChangedError{
				OldFingerprint: oldFP,
				NewFingerprint: ssh.FingerprintSHA256(key),
			}
		}
		info := HostKeyPromptInfo{
			Address:     addr,
			KeyType:     key.Type(),
			Fingerprint: ssh.FingerprintSHA256(key),
		}
		trust, err := t.askHostKey(ctx, info)
		if err != nil {
			return err
		}
		if !trust {
			return errSSHHostKeyRejected
		}
		if err := t.opts.KnownHosts.Put(addr, key.Type(), pubBlob); err != nil {
			return fmt.Errorf("persist trusted SSH host key: %w", err)
		}
		return nil
	}
}

// sshHandshakeContext runs ssh.NewClientConn with a hard context/deadline
// close on the underlying net.Conn (channel conns do not implement deadlines).
func sshHandshakeContext(ctx context.Context, raw net.Conn, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	type result struct {
		c    ssh.Conn
		ch   <-chan ssh.NewChannel
		reqs <-chan *ssh.Request
		err  error
	}
	out := make(chan result, 1)
	go func() {
		c, ch, reqs, err := ssh.NewClientConn(raw, addr, cfg)
		out <- result{c: c, ch: ch, reqs: reqs, err: err}
	}()
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	select {
	case r := <-out:
		if r.err != nil {
			_ = raw.Close()
			return nil, r.err
		}
		return ssh.NewClient(r.c, r.ch, r.reqs), nil
	case <-ctx.Done():
		_ = raw.Close()
		return nil, ctx.Err()
	case <-timer.C:
		_ = raw.Close()
		return nil, context.DeadlineExceeded
	}
}

func mustParsePublicKey(blob []byte) ssh.PublicKey {
	k, err := ssh.ParsePublicKey(blob)
	if err != nil {
		return nil
	}
	return k
}

func parseSSHSigner(pemText, passphrase string) (ssh.Signer, error) {
	signer, err := ssh.ParsePrivateKey([]byte(pemText))
	if err == nil {
		return signer, nil
	}
	var pm *ssh.PassphraseMissingError
	if errors.As(err, &pm) {
		if passphrase == "" {
			return nil, &SSHError{Kind: SSHErrKeyPassphraseRequired}
		}
		signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(pemText), []byte(passphrase))
		if err != nil {
			return nil, &SSHError{Kind: SSHErrKeyPassphraseInvalid}
		}
		return signer, nil
	}
	return nil, &SSHError{Kind: SSHErrInvalidSpec, Detail: "private_key"}
}

func classifySSHDialError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &SSHError{Kind: SSHErrSSHTimeout}
	}
	var changed *hostKeyChangedError
	if errors.As(err, &changed) {
		return &SSHError{Kind: SSHErrHostKeyChanged, Detail: changed.OldFingerprint + " -> " + changed.NewFingerprint, err: err}
	}
	if errors.Is(err, errSSHHostKeyRejected) {
		return &SSHError{Kind: SSHErrHostKeyRejected}
	}
	var pm *ssh.PassphraseMissingError
	if errors.As(err, &pm) {
		return &SSHError{Kind: SSHErrKeyPassphraseRequired}
	}
	var authErr *ssh.ServerAuthError
	if errors.As(err, &authErr) {
		return &SSHError{Kind: SSHErrSSHAuth, Detail: "authentication", err: err}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &SSHError{Kind: SSHErrSSHTimeout}
	}
	return &SSHError{Kind: SSHErrSSHUnreachable, err: err}
}

// cappedSink always drains the writer input (never backpressuring the SSH
// channel) while retaining only the newest maxBytes.
type cappedSink struct {
	mu      sync.Mutex
	max     int
	buf     []byte
	dropped bool
}

func (s *cappedSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(p)
	s.buf = append(s.buf, p...)
	if len(s.buf) > s.max {
		s.dropped = true
		s.buf = append([]byte(nil), s.buf[len(s.buf)-s.max:]...)
	}
	return n, nil
}

func (s *cappedSink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.buf)
}

// bootstrapOutput parses bounded FACT/STAGE/ARTEMIS_ERROR markers while
// io.Copy keeps draining stdout continuously.
type bootstrapOutput struct {
	mu         sync.Mutex
	facts      map[string]string
	keysSeen   int
	stage      string
	errCode    string
	errHex     string
	line       []byte
	discard    bool
	terminal   bool // after ARTEMIS_ERROR or ARTEMIS_READY ignore further markers
	stderrTail cappedSink
}

func newBootstrapOutput() *bootstrapOutput {
	b := &bootstrapOutput{facts: map[string]string{}}
	b.stderrTail.max = 16 << 10
	return b
}

func (b *bootstrapOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	for _, c := range p {
		if c == '\n' {
			b.flushLineLocked()
			b.line = b.line[:0]
			b.discard = false
			continue
		}
		if b.discard {
			continue
		}
		b.line = append(b.line, c)
		if len(b.line) > 8192 {
			// Oversized line: drop remainder up to newline, never buffer it.
			b.line = b.line[:0]
			b.discard = true
		}
	}
	return n, nil
}

func (b *bootstrapOutput) flushLineLocked() {
	if len(b.line) == 0 || b.terminal {
		return
	}
	line := string(bytes.TrimSuffix(b.line, []byte{'\r'}))
	switch {
	case strings.HasPrefix(line, "STAGE "):
		stage := strings.TrimSpace(strings.TrimPrefix(line, "STAGE "))
		if len(stage) <= 64 {
			b.stage = stage
		}
	case strings.HasPrefix(line, "FACT "):
		rest := strings.TrimPrefix(line, "FACT ")
		key, hexVal, ok := strings.Cut(strings.TrimSpace(rest), " ")
		if !ok || !safeFactKey(key) || len(hexVal) > 8192 || len(hexVal)%2 != 0 {
			return
		}
		raw, err := hex.DecodeString(hexVal)
		if err != nil || strings.IndexByte(string(raw), 0) >= 0 || strings.ContainsAny(string(raw), "\r\n") {
			return
		}
		if _, exists := b.facts[key]; !exists {
			b.keysSeen++
		}
		if b.keysSeen <= 64 {
			b.facts[key] = string(raw)
		}
	case strings.HasPrefix(line, "ARTEMIS_READY "):
		b.terminal = true
	case strings.HasPrefix(line, "ARTEMIS_ERROR ") || strings.HasPrefix(line, "ERROR "):
		rest := strings.TrimPrefix(line, "ARTEMIS_ERROR ")
		if strings.HasPrefix(line, "ERROR ") {
			rest = strings.TrimPrefix(line, "ERROR ")
		}
		code, hexDetail, _ := strings.Cut(strings.TrimSpace(rest), " ")
		b.errCode = code
		b.errHex = hexDetail
		b.terminal = true
	}
}

func safeFactKey(k string) bool {
	if k == "" || len(k) > 64 {
		return false
	}
	for _, r := range k {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			continue
		}
		return false
	}
	return true
}

func (b *bootstrapOutput) result() (map[string]string, string, string, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	facts := make(map[string]string, len(b.facts))
	for k, v := range b.facts {
		facts[k] = v
	}
	detail := ""
	if b.errHex != "" {
		if raw, err := hex.DecodeString(b.errHex); err == nil {
			detail = string(raw)
		}
	}
	if tail := strings.TrimSpace(b.stderrTail.String()); tail != "" {
		detail = strings.TrimSpace(detail + " " + tail)
	}
	return facts, b.stage, b.errCode, detail
}

type scriptRunResult struct {
	facts  map[string]string
	stage  string
	code   string
	detail string
}

func mapScriptFailure(code, detail string) error {
	kind := SSHErrInternal
	switch code {
	case "OS_UNSUPPORTED":
		kind = SSHErrUnsupportedOS
	case "ARCH_UNSUPPORTED":
		kind = SSHErrUnsupportedArch
	case "HOME_MISSING", "PATH_INVALID":
		kind = SSHErrPathInvalid
	case "PERM_DENIED":
		kind = SSHErrPermissionDenied
	case "DISK_FULL":
		kind = SSHErrDiskSpace
	case "LOCKED":
		kind = SSHErrDeployLocked
	case "SIZE_MISMATCH":
		kind = SSHErrSizeMismatch
	case "HASH_MISMATCH":
		kind = SSHErrHashMismatch
	case "STAGE_EXEC":
		kind = SSHErrStageExec
	case "PORT_INVALID":
		kind = SSHErrPortInvalid
	case "STOP_TIMEOUT":
		kind = SSHErrStopTimeout
	case "START_FAILED":
		kind = SSHErrStartFailed
	case "UNIT_CONFLICT":
		kind = SSHErrUnitConflict
	}
	return &SSHError{Kind: kind, Detail: detail}
}

func (t *SSHTask) runBootstrapScript(ctx context.Context, client *ssh.Client, args ...string) (scriptRunResult, error) {
	var cmd strings.Builder
	for _, kv := range t.opts.BootstrapEnv {
		key, val, ok := strings.Cut(kv, "=")
		if !ok || !safeFactKey(key) {
			continue
		}
		cmd.WriteString(key)
		cmd.WriteByte('=')
		cmd.WriteString(shellQuote(val))
		cmd.WriteByte(' ')
	}
	cmd.WriteString("/bin/sh -s --")
	for _, a := range args {
		cmd.WriteByte(' ')
		cmd.WriteString(shellQuote(a))
	}
	return t.runScriptCommand(ctx, client, cmd.String(), sshBootstrapScript)
}

func (t *SSHTask) runScriptCommand(ctx context.Context, client *ssh.Client, command, script string) (scriptRunResult, error) {
	sess, err := client.NewSession()
	if err != nil {
		return scriptRunResult{}, mapSessionError(ctx, err)
	}
	defer func() { _ = sess.Close() }()
	stdin, err := sess.StdinPipe()
	if err != nil {
		return scriptRunResult{}, mapSessionError(ctx, err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		return scriptRunResult{}, mapSessionError(ctx, err)
	}
	stderr, err := sess.StderrPipe()
	if err != nil {
		return scriptRunResult{}, mapSessionError(ctx, err)
	}
	parser := newBootstrapOutput()
	if err := sess.Start(command); err != nil {
		return scriptRunResult{}, mapSessionError(ctx, err)
	}

	var outWg sync.WaitGroup
	outWg.Add(2)
	go func() { defer outWg.Done(); _, _ = io.Copy(parser, stdout) }()
	go func() { defer outWg.Done(); _, _ = io.Copy(&parser.stderrTail, stderr) }()

	waitCh := make(chan error, 1)
	go func() { waitCh <- sess.Wait() }()
	stdinDone := make(chan struct{}, 1)
	go func() {
		_, _ = io.WriteString(stdin, script)
		_ = stdin.Close()
		stdinDone <- struct{}{}
	}()

	var runErr error
	select {
	case runErr = <-waitCh:
	case <-ctx.Done():
		_ = sess.Close()
		return scriptRunResult{}, ctx.Err()
	}
	_ = sess.Close()
	copiesDone := make(chan struct{}, 1)
	go func() { outWg.Wait(); copiesDone <- struct{}{} }()
	select {
	case <-copiesDone:
	case <-time.After(2 * time.Second):
	}
	select {
	case <-stdinDone:
	case <-time.After(2 * time.Second):
	}

	facts, stage, code, detail := parser.result()
	detail = redactSSHText(detail, t.secretSnapshot())
	if code != "" {
		return scriptRunResult{facts: facts, stage: stage, code: code, detail: detail}, mapScriptFailure(code, detail)
	}
	if runErr != nil {
		return scriptRunResult{facts: facts, stage: stage, detail: detail}, mapScriptFailure("START_FAILED", detail)
	}
	return scriptRunResult{facts: facts, stage: stage, detail: detail}, nil
}

func mapSessionError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return &SSHError{Kind: SSHErrSSHUnreachable, err: err}
}

func (t *SSHTask) runRemoteCommand(ctx context.Context, client *ssh.Client, command string) (string, error) {
	sess, err := client.NewSession()
	if err != nil {
		return "", mapSessionError(ctx, err)
	}
	defer func() { _ = sess.Close() }()
	out := &cappedSink{max: 16 << 10}
	errOut := &cappedSink{max: 4096}
	sess.Stdout = out
	sess.Stderr = errOut
	done := make(chan error, 1)
	go func() { done <- sess.Run(command) }()
	select {
	case err := <-done:
		if err != nil || out.dropped {
			return "", &SSHError{Kind: SSHErrInternal, Detail: redactSSHText(errOut.String(), t.secretSnapshot())}
		}
		return strings.TrimSpace(out.String()), nil
	case <-ctx.Done():
		_ = sess.Close()
		return "", ctx.Err()
	}
}

func (t *SSHTask) uploadBinary(ctx context.Context, client *ssh.Client, localPath, remotePath string, expectedSize int64) error {
	f, err := os.Open(localPath)
	if err != nil {
		return &SSHError{Kind: SSHErrReleaseDownload, err: err}
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || info.Size() != expectedSize {
		return &SSHError{Kind: SSHErrSizeMismatch}
	}
	sess, err := client.NewSession()
	if err != nil {
		return mapSessionError(ctx, err)
	}
	defer func() { _ = sess.Close() }()
	w, err := sess.StdinPipe()
	if err != nil {
		return mapSessionError(ctx, err)
	}
	errOut := &cappedSink{max: 8192}
	sess.Stdout = io.Discard
	sess.Stderr = errOut
	cmd := "umask 077; cat > " + shellQuote(remotePath)
	if err := sess.Start(cmd); err != nil {
		return mapSessionError(ctx, err)
	}
	t.setProgress(0, expectedSize)
	lastNotify := time.Now()
	reader := io.Reader(&sshProgressReader{
		r: io.LimitReader(f, expectedSize),
		note: func(n int64) {
			now := time.Now()
			if n == expectedSize || now.Sub(lastNotify) >= 150*time.Millisecond {
				lastNotify = now
				t.setProgress(n, expectedSize)
			}
		},
	})
	copyDone := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(w, reader)
		_ = w.Close()
		copyDone <- copyErr
	}()
	waitCh := make(chan error, 1)
	go func() { waitCh <- sess.Wait() }()

	select {
	case copyErr := <-copyDone:
		if copyErr != nil {
			_ = sess.Close()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &SSHError{Kind: SSHErrSSHUnreachable, Detail: redactSSHText(errOut.String(), t.secretSnapshot())}
		}
	case <-ctx.Done():
		_ = sess.Close()
		return ctx.Err()
	}
	select {
	case runErr := <-waitCh:
		if runErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &SSHError{Kind: SSHErrSSHUnreachable, Detail: redactSSHText(errOut.String(), t.secretSnapshot()), err: runErr}
		}
		return nil
	case <-ctx.Done():
		_ = sess.Close()
		return ctx.Err()
	}
}

type sshProgressReader struct {
	r    io.Reader
	note func(int64)
	seen int64
}

func (r *sshProgressReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.seen += int64(n)
	if n > 0 {
		r.note(r.seen)
	}
	return n, err
}

func newLoopbackHTTPClient(client *ssh.Client, loopbackAddr string, pin [32]byte) (*http.Client, *http.Transport) {
	tr := &http.Transport{
		TLSClientConfig:     clientkit.PinnedTLSConfig(pin),
		ForceAttemptHTTP2:   false,
		DisableCompression:  true,
		MaxIdleConns:        4,
		IdleConnTimeout:     15 * time.Second,
		TLSHandshakeTimeout: 8 * time.Second,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return client.DialContext(ctx, "tcp", loopbackAddr)
		},
	}
	return &http.Client{
		Transport: tr,
		Timeout:   20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, tr
}

func (t *SSHTask) fetchLoopbackMeta(ctx context.Context, hc *http.Client, base string, expectedPin [32]byte) (*protocol.Meta, error) {
	ctxReq, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctxReq, http.MethodGet, strings.TrimRight(base, "/")+"/meta", nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("meta status %d", resp.StatusCode)
	}
	var meta protocol.Meta
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&meta); err != nil {
		return nil, err
	}
	parsedPin, err := protocol.ParseFingerprint(meta.Fingerprint)
	if err != nil || parsedPin != expectedPin || meta.Fingerprint != protocol.FormatFingerprint(expectedPin) {
		return nil, &clientkit.PinMismatchError{Expected: protocol.FormatFingerprint(expectedPin), Actual: meta.Fingerprint}
	}
	return &meta, nil
}

func (t *SSHTask) readRemoteJSON(ctx context.Context, client *ssh.Client, path string, v any) error {
	out, err := t.runRemoteCommand(ctx, client, "cat "+shellQuote(path))
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return &SSHError{Kind: SSHErrInternal, Detail: "server.json invalid"}
	}
	return nil
}

type sshServerDiscovery struct {
	PID             int    `json:"pid"`
	Endpoint        string `json:"endpoint"`
	ProtocolVersion string `json:"protocolVersion"`
	ServerVersion   string `json:"serverVersion"`
	Fingerprint     string `json:"fingerprint"`
	StartedAt       int64  `json:"startedAt"`
}

func (d sshServerDiscovery) loopbackPort() (int, error) {
	u, err := url.Parse(d.Endpoint)
	if err != nil || u.Port() == "" {
		return 0, errors.New("invalid server.json endpoint")
	}
	p, err := strconv.Atoi(u.Port())
	if err != nil || p < 1 || p > 65535 {
		return 0, errors.New("invalid server.json port")
	}
	return p, nil
}

func pinFromFingerprint(fp string) ([32]byte, error) {
	return protocol.ParseFingerprint(fp)
}
