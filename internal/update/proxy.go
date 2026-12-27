package update

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// systemProxyTTL bounds how long a cached scutil snapshot is reused. A user
// toggling the macOS system proxy while Artemis is open sees it honored
// within half a minute without restarting the app.
const systemProxyTTL = 30 * time.Second

// systemProxyLookup runs one system-proxy query (macOS: scutil --proxy).
// Nil disables system-proxy resolution (non-macOS platforms stay on
// environment-variable proxy rules only).
type systemProxyLookup func(ctx context.Context) ([]byte, error)

// systemProxyConfig is one parsed snapshot of macOS SystemConfiguration proxy
// state. Addresses are pre-joined host:port strings.
type systemProxyConfig struct {
	httpHost  string
	httpPort  string
	httpsHost string
	httpsPort string
	socksHost string
	socksPort string
	enabledHT bool
	enabledHS bool
	enabledSK bool
	excepts   []string
}

// systemProxyResolver applies explicit proxy/NO_PROXY environment variables
// first and falls back to cached macOS system proxy settings. Explicit env
// proxy settings always win; NO_PROXY always bypasses.
type systemProxyResolver struct {
	lookup   systemProxyLookup
	envProxy func(*http.Request) (*url.URL, error)
	now      func() time.Time

	mu     sync.Mutex
	at     time.Time
	loaded bool
	cfg    systemProxyConfig
}

func newSystemProxyResolver(lookup systemProxyLookup, now func() time.Time) *systemProxyResolver {
	if now == nil {
		now = time.Now
	}
	return &systemProxyResolver{lookup: lookup, envProxy: http.ProxyFromEnvironment, now: now}
}

// proxyFor is an http.Transport Proxy function.
func (r *systemProxyResolver) proxyFor(req *http.Request) (*url.URL, error) {
	if r.envProxy != nil {
		if p, err := r.envProxy(req); err != nil || p != nil {
			return p, err
		}
	}
	if envNoProxyMatch(req.URL.Hostname()) {
		return nil, nil
	}
	if r.lookup == nil {
		return nil, nil
	}
	return r.currentConfig().proxyURL(req.URL), nil
}

func (r *systemProxyResolver) currentConfig() systemProxyConfig {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.loaded && r.now().Sub(r.at) < systemProxyTTL {
		return r.cfg
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := r.lookup(ctx)
	r.at = r.now()
	r.loaded = true
	// A scutil failure never fails an update request: keep the last-known
	// config (zero value on the very first failure = direct) and return nil.
	if err != nil {
		return r.cfg
	}
	r.cfg = parseScutilProxy(string(out))
	return r.cfg
}

// proxyURL picks a proxy for u, returning nil for direct. HTTP/HTTPS proxies
// are spoken to over plain TCP with CONNECT (hence scheme http:// even for an
// HTTPS target, matching macOS HTTPSProxy semantics); SOCKS uses socks5://.
func (c systemProxyConfig) proxyURL(u *url.URL) *url.URL {
	if bypassSystemProxy(u.Hostname(), c.excepts) {
		return nil
	}
	var hostPort string
	switch u.Scheme {
	case "https":
		if c.enabledHS && c.httpsHost != "" && c.httpsPort != "" {
			hostPort = net.JoinHostPort(c.httpsHost, c.httpsPort)
		} else if c.enabledHT && c.httpHost != "" && c.httpPort != "" {
			hostPort = net.JoinHostPort(c.httpHost, c.httpPort)
		} else if c.enabledSK && c.socksHost != "" && c.socksPort != "" {
			return &url.URL{Scheme: "socks5", Host: net.JoinHostPort(c.socksHost, c.socksPort)}
		}
	case "http":
		if c.enabledHT && c.httpHost != "" && c.httpPort != "" {
			hostPort = net.JoinHostPort(c.httpHost, c.httpPort)
		} else if c.enabledHS && c.httpsHost != "" && c.httpsPort != "" {
			hostPort = net.JoinHostPort(c.httpsHost, c.httpsPort)
		} else if c.enabledSK && c.socksHost != "" && c.socksPort != "" {
			return &url.URL{Scheme: "socks5", Host: net.JoinHostPort(c.socksHost, c.socksPort)}
		}
	}
	if hostPort == "" {
		return nil
	}
	return &url.URL{Scheme: "http", Host: hostPort}
}

// bypassSystemProxy applies loopback safety plus macOS ExceptionsList rules.
func bypassSystemProxy(host string, excepts []string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" || h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	for _, rule := range excepts {
		if matchBypassToken(h, rule) {
			return true
		}
	}
	return false
}

// matchBypassToken matches one NO_PROXY or ExceptionsList token against a
// lowercased bare hostname (already stripped of port and trailing dot).
func matchBypassToken(host, token string) bool {
	t := strings.ToLower(strings.TrimSpace(token))
	if t == "" {
		return false
	}
	if t == "*" {
		return true
	}
	if t == "<local>" {
		return !strings.Contains(host, ".")
	}
	// Strip an optional :port suffix from NO_PROXY entries like example.com:443
	// (bare IPv6 literals have >=2 colons and do not match SplitHostPort without brackets).
	if strings.Count(t, ":") == 1 {
		if hh, _, err := net.SplitHostPort(t); err == nil {
			t = hh
		}
	}
	if strings.Contains(t, "/") {
		_, cidr, err := net.ParseCIDR(t)
		ip := net.ParseIP(host)
		return err == nil && ip != nil && cidr.Contains(ip)
	}
	if ip := net.ParseIP(strings.Trim(t, "[]")); ip != nil {
		hip := net.ParseIP(host)
		return hip != nil && ip.Equal(hip)
	}
	t = strings.TrimSuffix(t, ".")
	if strings.HasPrefix(t, "*.") {
		return strings.HasSuffix(host, t[1:])
	}
	if strings.HasPrefix(t, ".") {
		return strings.HasSuffix(host, t) || host == t[1:]
	}
	return host == t || strings.HasSuffix(host, "."+t)
}

func envNoProxyMatch(host string) bool {
	raw := os.Getenv("NO_PROXY")
	if raw == "" {
		raw = os.Getenv("no_proxy")
	}
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	for _, part := range strings.Split(raw, ",") {
		if matchBypassToken(h, part) {
			return true
		}
	}
	return false
}

// parseScutilProxy parses `/usr/sbin/scutil --proxy` dictionary output. It
// reads simple `Key : Value` lines plus the `ExceptionsList` array block.
func parseScutilProxy(out string) systemProxyConfig {
	var c systemProxyConfig
	inExceptions := false
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if inExceptions {
			if trimmed == "}" {
				inExceptions = false
				continue
			}
			if _, val, ok := strings.Cut(trimmed, " : "); ok && val != "" {
				c.excepts = append(c.excepts, val)
			}
			continue
		}
		key, val, ok := strings.Cut(trimmed, " : ")
		if !ok {
			continue
		}
		if key == "ExceptionsList" && strings.Contains(val, "<array>") {
			inExceptions = true
			continue
		}
		switch key {
		case "HTTPEnable":
			c.enabledHT = val == "1"
		case "HTTPProxy":
			c.httpHost = strings.Trim(val, "[]")
		case "HTTPPort":
			c.httpPort = cleanPort(val)
		case "HTTPSEnable":
			c.enabledHS = val == "1"
		case "HTTPSProxy":
			c.httpsHost = strings.Trim(val, "[]")
		case "HTTPSPort":
			c.httpsPort = cleanPort(val)
		case "SOCKSEnable":
			c.enabledSK = val == "1"
		case "SOCKSProxy":
			c.socksHost = strings.Trim(val, "[]")
		case "SOCKSPort":
			c.socksPort = cleanPort(val)
		}
	}
	return c
}

func cleanPort(v string) string {
	v = strings.TrimSpace(v)
	if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 65535 {
		return strconv.Itoa(n)
	}
	return ""
}
