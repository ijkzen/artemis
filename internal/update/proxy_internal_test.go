package update

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const scutilFixture = `<dictionary> {
  ExceptionsList : <array> {
    0 : 127.0.0.1
    1 : 192.168.0.0/16
    2 : 10.0.0.0/8
    3 : 172.16.0.0/12
    4 : localhost
    5 : *.local
    6 : *.crashlytics.com
    7 : <local>
  }
  FTPPassive : 1
  HTTPEnable : 1
  HTTPPort : 7897
  HTTPProxy : 127.0.0.1
  HTTPSEnable : 1
  HTTPSPort : 7898
  HTTPSProxy : 127.0.0.1
  ProxyAutoConfigEnable : 0
  SOCKSEnable : 1
  SOCKSPort : 7899
  SOCKSProxy : 127.0.0.1
}`

func testReq(t *testing.T, raw string) *http.Request {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Request{URL: u}
}

// TestScutilParserAndProxySelection checks macOS proxy URL scheme semantics
// (HTTPS target still speaks plain HTTP CONNECT to the proxy) and fallback
// order across HTTPS/HTTP/SOCKS entries.
func TestScutilParserAndProxySelection(t *testing.T) {
	t.Parallel()
	c := parseScutilProxy(scutilFixture)
	if !c.enabledHT || !c.enabledHS || !c.enabledSK || len(c.excepts) != 8 {
		t.Fatalf("parsed flags/excepts wrong: %+v", c)
	}
	if got := c.proxyURL(testReq(t, "https://github.com/x").URL).String(); got != "http://127.0.0.1:7898" {
		t.Errorf("https proxy = %q, want http://127.0.0.1:7898", got)
	}
	if got := c.proxyURL(testReq(t, "http://example.test/x").URL).String(); got != "http://127.0.0.1:7897" {
		t.Errorf("http proxy = %q, want http://127.0.0.1:7897", got)
	}

	// HTTPS proxy off -> HTTP proxy fallback; both off -> SOCKS.
	c.enabledHS = false
	if got := c.proxyURL(testReq(t, "https://github.com").URL).String(); got != "http://127.0.0.1:7897" {
		t.Errorf("fallback http proxy = %q", got)
	}
	c.enabledHT = false
	if got := c.proxyURL(testReq(t, "https://github.com").URL).String(); got != "socks5://127.0.0.1:7899" {
		t.Errorf("socks fallback = %q, want socks5://127.0.0.1:7899", got)
	}
	c.enabledSK = false
	if got := c.proxyURL(testReq(t, "https://github.com").URL); got != nil {
		t.Errorf("all disabled should return nil, got %v", got)
	}
}

// TestExceptionsListMatching proves every macOS exception class is honored
// without over-matching lookalike domains.
func TestExceptionsListMatching(t *testing.T) {
	t.Parallel()
	c := parseScutilProxy(scutilFixture)
	bypass := []string{
		"localhost", "127.0.0.1", "192.168.1.23", "10.20.30.40", "172.16.0.1",
		"printer.local", "app.crashlytics.com", "intranet", "host123", "[::1]",
		"notlocal", "local", // <local> matches any hostname without a dot
	}
	for _, h := range bypass {
		if !bypassSystemProxy(h, c.excepts) {
			t.Errorf("expected bypass for %q, got proxied", h)
		}
	}
	proxied := []string{
		"github.com", "8.8.8.8", "192.169.0.1", "11.0.0.1", "evilcrashlytics.com",
		"notlocal.test", // dotted, so neither *.local nor <local>
	}
	for _, h := range proxied {
		if bypassSystemProxy(h, c.excepts) {
			t.Errorf("expected proxy for %q, got bypass", h)
		}
	}
}

// TestProxyResolverEnvPrecedenceAndTTL proves explicit proxy env and NO_PROXY
// win, cached system proxy avoids per-request scutil forks, follows proxy
// changes after 30s, and degrades safely on scutil errors.
func TestProxyResolverEnvPrecedenceAndTTL(t *testing.T) {
	t.Setenv("NO_PROXY", "bypass.test,10.0.0.0/8")

	nowVal := time.Unix(1000, 0)
	now := func() time.Time { return nowVal }
	var calls atomic.Int32
	cfgText := scutilFixture
	lookupErr := error(nil)
	lookup := func(context.Context) ([]byte, error) {
		n := calls.Add(1)
		if lookupErr != nil {
			return nil, lookupErr
		}
		if n >= 2 {
			cfgText = strings.Replace(cfgText, "HTTPSPort : 7898", "HTTPSPort : 9999", 1)
		}
		return []byte(cfgText), nil
	}

	r := newSystemProxyResolver(lookup, now)
	// Stub env proxy decision so stdlib's process-lifetime env memoization
	// never leaks between tests.
	envProxyURL, _ := url.Parse("http://127.0.0.1:5555")
	var explicitEnv bool
	r.envProxy = func(*http.Request) (*url.URL, error) {
		if explicitEnv {
			return envProxyURL, nil
		}
		return nil, nil
	}

	// 1. Explicit env proxy wins over system proxy and triggers no lookup.
	explicitEnv = true
	p, err := r.proxyFor(testReq(t, "https://github.com"))
	if err != nil || p == nil || p.String() != "http://127.0.0.1:5555" || calls.Load() != 0 {
		t.Fatalf("explicit env proxy not honored: p=%v err=%v calls=%d", p, err, calls.Load())
	}
	explicitEnv = false

	// 2. NO_PROXY bypasses system proxy without calling lookup.
	p, err = r.proxyFor(testReq(t, "https://bypass.test/x"))
	if err != nil || p != nil || calls.Load() != 0 {
		t.Fatalf("NO_PROXY domain not honored: p=%v err=%v calls=%d", p, err, calls.Load())
	}
	p, err = r.proxyFor(testReq(t, "https://10.1.2.3/x"))
	if err != nil || p != nil || calls.Load() != 0 {
		t.Fatalf("NO_PROXY CIDR not honored: p=%v err=%v calls=%d", p, err, calls.Load())
	}

	// 3. First system lookup cached for 30s: repeated calls do not re-fork.
	for i := 0; i < 5; i++ {
		p, err = r.proxyFor(testReq(t, "https://github.com"))
		if err != nil || p == nil || p.String() != "http://127.0.0.1:7898" {
			t.Fatalf("cached proxy = %v err=%v", p, err)
		}
		nowVal = nowVal.Add(2 * time.Second)
	}
	if calls.Load() != 1 {
		t.Fatalf("lookup called %d times inside TTL, want 1", calls.Load())
	}

	// 4. After TTL the new system port is picked up.
	nowVal = nowVal.Add(31 * time.Second)
	p, err = r.proxyFor(testReq(t, "https://github.com"))
	if err != nil || p == nil || p.String() != "http://127.0.0.1:9999" {
		t.Fatalf("after TTL proxy = %v, want refreshed port 9999 (err=%v)", p, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("lookup calls = %d after TTL, want 2", calls.Load())
	}

	// 5. Transient lookup failure keeps last-known proxy and returns no hard error.
	lookupErr = errors.New("scutil failed")
	nowVal = nowVal.Add(31 * time.Second)
	p, err = r.proxyFor(testReq(t, "https://github.com"))
	if err != nil || p == nil || p.String() != "http://127.0.0.1:9999" {
		t.Fatalf("stale fallback on lookup error = %v err=%v", p, err)
	}

	// 6. Fresh resolver with failing lookup returns nil proxy, no error.
	fresh := newSystemProxyResolver(func(context.Context) ([]byte, error) {
		return nil, errors.New("scutil missing")
	}, nil)
	p, err = fresh.proxyFor(testReq(t, "https://github.com"))
	if err != nil || p != nil {
		t.Fatalf("failing lookup on fresh resolver = %v, %v; want nil, nil", p, err)
	}
}

// TestSystemProxyEndToEndConnectTunnel proves an HTTPS URL with a system
// proxy configured actually opens its TCP connection to the proxy and issues
// CONNECT github.com:443 — not a direct dial to github.com.
func TestSystemProxyEndToEndConnectTunnel(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	type seenResult struct {
		line string
		err  error
	}
	seen := make(chan seenResult, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			seen <- seenResult{err: err}
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		reqLine, err := bufio.NewReader(conn).ReadString('\n')
		seen <- seenResult{line: strings.TrimSpace(reqLine), err: err}
		_, _ = conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
	}()

	_, port, _ := net.SplitHostPort(ln.Addr().String())
	fakeScutil := fmt.Sprintf(`<dictionary> {
  HTTPEnable : 1
  HTTPProxy : 127.0.0.1
  HTTPPort : %s
  HTTPSEnable : 1
  HTTPSProxy : 127.0.0.1
  HTTPSPort : %s
}`, port, port)
	resolver := newSystemProxyResolver(func(context.Context) ([]byte, error) {
		return []byte(fakeScutil), nil
	}, nil)
	resolver.envProxy = func(*http.Request) (*url.URL, error) { return nil, nil }

	// Use the shared test transport's clone with our Proxy func; short
	// timeout bounds TLS teardown after CONNECT confirms proxy usage.
	tr := &http.Transport{Proxy: resolver.proxyFor, TLSHandshakeTimeout: 2 * time.Second}
	client := &http.Client{Transport: tr}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://github.com/example", nil)
	_, doErr := client.Do(req)
	select {
	case s := <-seen:
		if s.err != nil {
			t.Fatalf("proxy accept/read failed: %v", s.err)
		}
		if s.line != "CONNECT github.com:443 HTTP/1.1" {
			t.Fatalf("proxy received line %q, want CONNECT github.com:443", s.line)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("proxy never saw a connection (direct dial happened? client err=%v)", doErr)
	}
	tr.CloseIdleConnections()
}
