package provider

import (
	"net"
	"net/url"
	"strings"
)

// ValidBaseURL is the endpoint shape every adapter can accept, and the one
// shape the configuration editor and the runtime share: absolute http/https,
// a host, no userinfo, no fragment, and http only for a loopback or private
// host — a public endpoint always speaks HTTPS.
func ValidBaseURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return false
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return false
	}
	if parsed.Scheme == "http" {
		host := parsed.Hostname()
		if !strings.EqualFold(host, "localhost") {
			ip := net.ParseIP(host)
			if ip == nil || (!ip.IsLoopback() && !ip.IsPrivate()) {
				return false
			}
		}
	}
	return true
}

// RedactedBaseURL is a baseURL as an API response may carry it: without
// userinfo, query values, or a fragment (SEC-12). A URL that does not parse
// comes back unchanged — it failed the shape check elsewhere.
func RedactedBaseURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if parsed.User == nil && parsed.RawQuery == "" && parsed.Fragment == "" {
		return raw
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}
