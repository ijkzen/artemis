package relay

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// defaultTrustedProxies is the loopback range: a local TLS-terminating proxy
// is the default deployment the X-Forwarded-For path is built for.
func defaultTrustedProxies() []string {
	return []string{"127.0.0.0/8", "::1/128"}
}

// parseCIDRs parses the configured trusted proxies, falling back to the
// defaults when the config carries none.
func parseCIDRs(configured []string, fallback []string) ([]*net.IPNet, error) {
	if len(configured) == 0 {
		configured = fallback
	}
	nets := make([]*net.IPNet, 0, len(configured))
	for _, raw := range configured {
		_, parsed, err := net.ParseCIDR(raw)
		if err != nil {
			return nil, fmt.Errorf("config: trusted_proxies: %s is not a CIDR", raw)
		}
		nets = append(nets, parsed)
	}
	return nets, nil
}

// clientIP returns the untruncated IP a request came from. A trusted
// proxy's X-Forwarded-For is honored: the leftmost untrusted hop wins.
func clientIP(r *http.Request, trusted []*net.IPNet) string {
	remote, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remote = r.RemoteAddr
	}
	ip := net.ParseIP(remote)
	if ip == nil {
		return remote
	}
	if !ipInNets(ip, trusted) {
		return ip.String()
	}
	forwarded := r.Header.Values("X-Forwarded-For")
	if len(forwarded) == 0 {
		return ip.String()
	}
	// Walk the chain from right to left; the first untrusted address is the
	// client, and everything right of it is the proxy chain.
	hops := strings.Split(strings.Join(forwarded, ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		hop := strings.TrimSpace(hops[i])
		parsed := net.ParseIP(hop)
		if parsed == nil {
			continue
		}
		if !ipInNets(parsed, trusted) {
			return parsed.String()
		}
	}
	// Every hop is trusted: the client is the leftmost entry.
	if hop := strings.TrimSpace(hops[0]); net.ParseIP(hop) != nil {
		return hop
	}
	return ip.String()
}

func ipInNets(ip net.IP, nets []*net.IPNet) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// TruncateIP renders a client IP for the log outside debug: /24 for IPv4 and
// /48 for IPv6, so an individual address is not recoverable.
func TruncateIP(ip string) string {
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return "unknown"
	}
	if v4 := parsed.To4(); v4 != nil {
		return fmt.Sprintf("%d.%d.%d.0/24", v4[0], v4[1], v4[2])
	}
	// The first three hextets are the 48-bit prefix.
	return fmt.Sprintf("%x:%x:%x00::/48",
		int(parsed[0])<<8|int(parsed[1]),
		int(parsed[2])<<8|int(parsed[3]),
		int(parsed[4])<<8|int(parsed[5]))
}

// logIP renders a client IP for a log record: truncated unless the level is
// debug.
func logIP(ip string, debug bool) string {
	if debug {
		return ip
	}
	return TruncateIP(ip)
}
