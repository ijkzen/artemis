// Package safeurl fetches remote instruction and skill documents through a
// guarded HTTPS client.
//
// A project-controlled URL is untrusted. The client resolves a host once,
// rejects every non-public address, dials the validated address instead of
// resolving again, disables environment proxies, revalidates every redirect,
// and caps the response size and time. Global configuration is user authority
// and may opt into non-public destinations with AllowNonPublic.
package safeurl

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

// Fetch errors, matched with errors.Is.
var (
	// ErrScheme reports a URL that is not HTTPS.
	ErrScheme = errors.New("safeurl: URL must use HTTPS")
	// ErrUserinfo reports a URL carrying credentials.
	ErrUserinfo = errors.New("safeurl: URL must not carry user information")
	// ErrHost reports a URL with no host.
	ErrHost = errors.New("safeurl: URL has no host")
	// ErrNonPublic reports a destination in a reserved, private, link-local,
	// multicast, documentation, or metadata range.
	ErrNonPublic = errors.New("safeurl: destination is not a public address")
	// ErrUnresolved reports a host that resolved to no address.
	ErrUnresolved = errors.New("safeurl: host resolved to no address")
	// ErrTooLarge reports a response over the body cap.
	ErrTooLarge = errors.New("safeurl: response exceeds the size cap")
	// ErrStatus reports a non-2xx response.
	ErrStatus = errors.New("safeurl: unexpected response status")
	// ErrRedirect reports too many redirects.
	ErrRedirect = errors.New("safeurl: too many redirects")
)

// Defaults for a guarded fetch.
const (
	DefaultMaxBytes     int64 = 1 << 20
	DefaultTimeout            = 5 * time.Second
	DefaultMaxRedirects       = 3
)

// Options configures a Client.
type Options struct {
	// AllowNonPublic permits loopback, private, link-local, and other reserved
	// destinations. It is for global, user-authored configuration only.
	AllowNonPublic bool
	// Resolve resolves a hostname to addresses. Nil uses the system resolver.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// Dial replaces the guarded dialer. It is for tests only: the address has
	// already been validated, but the replacement must not resolve again.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// TLSConfig overrides the client TLS configuration. Nil uses the system
	// roots.
	TLSConfig *tls.Config
	// MaxBytes bounds the response body. Zero uses DefaultMaxBytes.
	MaxBytes int64
	// Timeout bounds the whole fetch. Zero uses DefaultTimeout.
	Timeout time.Duration
	// MaxRedirects bounds followed redirects. Zero uses DefaultMaxRedirects.
	MaxRedirects int
}

// Client is a guarded HTTPS fetcher.
type Client struct {
	allowNonPublic bool
	resolve        func(ctx context.Context, host string) ([]netip.Addr, error)
	dial           func(ctx context.Context, network, address string) (net.Conn, error)
	http           *http.Client
	maxBytes       int64
	timeout        time.Duration
	maxRedirects   int
}

// New returns a guarded client.
func New(opts Options) *Client {
	client := &Client{
		allowNonPublic: opts.AllowNonPublic,
		resolve:        opts.Resolve,
		maxBytes:       opts.MaxBytes,
		timeout:        opts.Timeout,
		maxRedirects:   opts.MaxRedirects,
	}
	if client.resolve == nil {
		client.resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	if client.maxBytes <= 0 {
		client.maxBytes = DefaultMaxBytes
	}
	if client.timeout <= 0 {
		client.timeout = DefaultTimeout
	}
	if client.maxRedirects <= 0 {
		client.maxRedirects = DefaultMaxRedirects
	}
	if opts.Dial != nil {
		client.dial = opts.Dial
	} else {
		client.dial = client.guardedDial
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           client.dial,
		TLSClientConfig:       opts.TLSConfig,
		TLSHandshakeTimeout:   client.timeout,
		DisableCompression:    true,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          2,
		IdleConnTimeout:       30 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	client.http = &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > client.maxRedirects {
				return fmt.Errorf("%w: more than %d", ErrRedirect, client.maxRedirects)
			}
			return client.validateTarget(req.Context(), req.URL, false)
		},
	}
	return client
}

// Transport returns the guarded transport and redirect policy as an
// http.Client a caller can reuse for its own requests. A Streamable HTTP MCP
// client uses it, so a remote server gets the same SSRF policy, proxy
// suppression, and redirect validation as a fetched document. The client's
// own byte cap and timeout do not apply: the caller bounds its protocol.
func (c *Client) Transport() *http.Client {
	client := *c.http
	return &client
}

// CheckTarget validates an absolute URL against the same policy Fetch uses.
// A caller that speaks its own protocol, such as an MCP client, validates the
// endpoint once before connecting.
func (c *Client) CheckTarget(ctx context.Context, rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ErrScheme
	}
	return c.validateTarget(ctx, parsed, false)
}

// Fetch retrieves one document. It returns the raw body, never a transformed
// form.
func (c *Client) Fetch(ctx context.Context, rawURL string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("safeurl: parse URL: %w", err)
	}
	if err := c.validateTarget(ctx, parsed, false); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("safeurl: build request: %w", err)
	}
	req.Header.Set("User-Agent", "artemis-instructions/1")
	req.Header.Set("Accept", "text/markdown, text/plain;q=0.9")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: %d", ErrStatus, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("safeurl: read response: %w", err)
	}
	if int64(len(body)) > c.maxBytes {
		return nil, ErrTooLarge
	}
	return body, nil
}

// validateTarget checks an absolute URL and, unless allowAddress is set,
// resolves it and rejects every non-public address. CheckRedirect calls it
// with the redirected URL, so a public URL cannot redirect into the local
// network.
func (c *Client) validateTarget(ctx context.Context, target *url.URL, allowAddress bool) error {
	if target.Scheme != "https" {
		return ErrScheme
	}
	if target.User != nil {
		return ErrUserinfo
	}
	if target.Hostname() == "" {
		return ErrHost
	}
	if allowAddress {
		return nil
	}
	_, err := c.resolveAndValidate(ctx, target.Hostname())
	return err
}

// resolveAndValidate resolves once and checks every returned address. A host
// that resolves to any non-public address is refused whole, so a round-robin
// record cannot smuggle one.
func (c *Client) resolveAndValidate(ctx context.Context, host string) ([]netip.Addr, error) {
	if address, err := netip.ParseAddr(host); err == nil {
		if err := c.checkAddress(address); err != nil {
			return nil, err
		}
		return []netip.Addr{address}, nil
	}
	addresses, err := c.resolve(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("safeurl: resolve %s: %w", host, err)
	}
	if len(addresses) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrUnresolved, host)
	}
	for _, address := range addresses {
		if err := c.checkAddress(address); err != nil {
			return nil, fmt.Errorf("%w: %s resolves to %s", ErrNonPublic, host, address)
		}
	}
	return addresses, nil
}

func (c *Client) checkAddress(address netip.Addr) error {
	if c.allowNonPublic {
		return nil
	}
	return CheckAddress(address)
}

// guardedDial resolves the host once, validates every address, and dials a
// validated IP literal. The control hook re-checks the address the kernel is
// about to connect to, so a fallback or a changed record cannot bypass the
// validation.
func (c *Client) guardedDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("safeurl: dial address: %w", err)
	}
	addresses, err := c.resolveAndValidate(ctx, host)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, target := range addresses {
		dialer := &net.Dialer{
			Timeout: c.timeout,
			Control: func(_, address string, _ syscall.RawConn) error {
				return c.checkDialPeer(address)
			},
		}
		targetAddress := net.JoinHostPort(target.String(), port)
		conn, err := dialer.DialContext(ctx, network, targetAddress)
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = ErrUnresolved
	}
	return nil, lastErr
}

// checkDialPeer re-checks the peer the kernel is about to connect to. A
// net.Dialer Control hook receives the remote address as "IP:port" (the
// address it is dialing, not a bare address), so the port is split off before
// the address is parsed. An address that cannot be parsed fails closed.
func (c *Client) checkDialPeer(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ErrNonPublic
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return ErrNonPublic
	}
	if c.allowNonPublic {
		return nil
	}
	return CheckAddress(peer)
}

// CheckAddress rejects an address in a special-purpose, private, link-local,
// metadata, multicast, documentation, or benchmark range. It is exported so
// configuration validation can reuse the same policy.
//
// A scoped address (fe80::1%en0) is checked by its address part: the zone only
// names the interface the address is scoped to, and netip.Prefix.Contains
// reports false for any zoned address, so leaving the zone in place would let
// link-local destinations pass every denied prefix.
//
// netip.Addr.IsPrivate is deliberately not the policy: it misses CGNAT,
// link-local metadata, documentation, benchmark, multicast, and reserved
// ranges.
func CheckAddress(address netip.Addr) error {
	if !address.IsValid() {
		return ErrNonPublic
	}
	address = address.Unmap().WithZone("")
	if address.Is4() {
		if containsAny(v4Denied, address) {
			return ErrNonPublic
		}
		return nil
	}
	// An IPv4-mapped address was unmapped above. The remaining IPv6 checks
	// cover IPv4-compatible, NAT64, and 6to4 forms that can carry a private
	// IPv4 destination.
	if containsAny(v6Denied, address) {
		return ErrNonPublic
	}
	if embedded, ok := embeddedIPv4(address); ok {
		return CheckAddress(embedded)
	}
	return nil
}

// embeddedIPv4 extracts the IPv4 destination of an IPv4-compatible, NAT64, or
// 6to4 address. It returns false when the address carries no embedded IPv4.
func embeddedIPv4(address netip.Addr) (netip.Addr, bool) {
	bytes := address.As16()
	switch {
	case address.Is6() && bytes[0] == 0 && bytes[1] == 0 && bytes[2] == 0 &&
		bytes[3] == 0 && bytes[4] == 0 && bytes[5] == 0 && bytes[6] == 0 &&
		bytes[7] == 0 && bytes[8] == 0 && bytes[9] == 0 && bytes[10] == 0 &&
		bytes[11] == 0:
		// ::a.b.c.d
		return netip.AddrFrom4([4]byte{bytes[12], bytes[13], bytes[14], bytes[15]}), true
	case bytes[0] == 0x00 && bytes[1] == 0x64 && bytes[2] == 0xff && bytes[3] == 0x9b &&
		bytes[4] == 0 && bytes[5] == 0 && bytes[6] == 0 && bytes[7] == 0 &&
		bytes[8] == 0 && bytes[9] == 0 && bytes[10] == 0 && bytes[11] == 0:
		// 64:ff9b::a.b.c.d
		return netip.AddrFrom4([4]byte{bytes[12], bytes[13], bytes[14], bytes[15]}), true
	case bytes[0] == 0x20 && bytes[1] == 0x02:
		// 2002:xxxx:xxxx::/48 carries the tunnel's IPv4 after the /16.
		return netip.AddrFrom4([4]byte{bytes[2], bytes[3], bytes[4], bytes[5]}), true
	}
	return netip.Addr{}, false
}

var (
	v4Denied = mustPrefixes(
		"0.0.0.0/8",       // "this network"
		"10.0.0.0/8",      // RFC 1918
		"100.64.0.0/10",   // CGNAT
		"127.0.0.0/8",     // loopback
		"169.254.0.0/16",  // link-local, including cloud metadata
		"172.16.0.0/12",   // RFC 1918
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // documentation
		"192.88.99.0/24",  // 6to4 relay anycast
		"192.168.0.0/16",  // RFC 1918
		"198.18.0.0/15",   // benchmark
		"198.51.100.0/24", // documentation
		"203.0.113.0/24",  // documentation
		"224.0.0.0/4",     // multicast
		"240.0.0.0/4",     // reserved, including broadcast
	)
	v6Denied = mustPrefixes(
		"::/96",          // IPv4-compatible and unspecified/loopback
		"64:ff9b::/96",   // NAT64
		"64:ff9b:1::/48", // local-use NAT64
		"100::/64",       // discard
		"2001::/32",      // Teredo
		"2001:10::/28",   // ORCHID
		"2001:db8::/32",  // documentation
		"3fff::/20",      // documentation
		"fc00::/7",       // unique local
		"fe80::/10",      // link-local
		"ff00::/8",       // multicast
	)
)

func mustPrefixes(values ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			panic("safeurl: bad denied prefix " + value)
		}
		out = append(out, prefix)
	}
	return out
}

func containsAny(prefixes []netip.Prefix, address netip.Addr) bool {
	for _, prefix := range prefixes {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}
