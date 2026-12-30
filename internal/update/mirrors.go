package update

import (
	"net/url"
	"os"
	"strings"
)

// EnvUpdateMirrors overrides the default public GitHub prefix mirrors. It is
// a comma-separated list of URL prefixes (each receives /<full GitHub URL>);
// setting it to an empty string disables public mirrors entirely.
const EnvUpdateMirrors = "ARTEMIS_UPDATE_MIRRORS"

// DefaultGitHubMirrors are public welfare GitHub URL-prefix proxies used only
// as fallback transport when direct GitHub release URLs fail. Each entry was
// verified on 2026-12-30 from both a mainland Aliyun host (direct, where
// github.com intermittently stalls) and a non-proxy client network to return:
//   - artemis-release.json and artemis-release.json.sig with HTTP 200,
//   - the full artemisd-0.1.11-linux-amd64 binary (8,345,828 bytes) whose
//     SHA-256 equals the signed manifest's 5ec34969...13ff91,
//   - redirects staying on HTTPS and serving bytes from the mirror itself
//     rather than bouncing back to github.com.
//
// These mirrors are untrusted transport (see threat model UPD-1): every
// manifest is still verified with the embedded Ed25519 key before use and
// every artifact by size, SHA-256 and raw-digest Ed25519 signature.
var DefaultGitHubMirrors = []string{
	"https://ghproxy.imciel.com",
	"https://github.ednovas.xyz",
	"https://fastgit.cc",
	"https://gh-proxy.com",
	"https://ghproxy.icu",
}

// usePublicMirrors reports whether public GitHub prefix mirrors may be used.
// A custom directory-layout BaseURL (private mirror, ARTEMIS_UPDATE_BASE_URL,
// SSH MirrorURL, or loopback test server) already names its own mirror and is
// never wrapped inside a public URL-prefix proxy.
func (s *Source) usePublicMirrors() bool {
	return s.baseURL() == DefaultBaseURL
}

// mirrors resolves the ordered, validated mirror prefixes. Source.Mirrors
// wins when non-nil (an explicit empty slice disables mirrors); otherwise
// ARTEMIS_UPDATE_MIRRORS is honored when present, then DefaultGitHubMirrors.
// Non-HTTPS (except loopback) entries and entries with query/fragment strings
// are skipped so a misconfigured mirror cannot downgrade transport.
func (s *Source) mirrors() []string {
	if !s.usePublicMirrors() {
		return nil
	}
	var raw []string
	switch {
	case s.Mirrors != nil:
		raw = s.Mirrors
	default:
		if env, ok := os.LookupEnv(EnvUpdateMirrors); ok {
			raw = strings.Split(env, ",")
		} else {
			raw = DefaultGitHubMirrors
		}
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		item = strings.TrimRight(strings.TrimSpace(item), "/")
		if item == "" || seen[item] {
			continue
		}
		u, err := url.Parse(item)
		if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			continue
		}
		if err := checkScheme(u); err != nil {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

// checkBaseURLs returns official manifest directory first, then each public
// mirror prefix wrapping that official URL.
func (s *Source) checkBaseURLs() []string {
	base := s.baseURL()
	mirrors := s.mirrors()
	if len(mirrors) == 0 {
		return []string{base}
	}
	out := make([]string, 0, len(mirrors)+1)
	out = append(out, base)
	for _, m := range mirrors {
		out = append(out, m+"/"+base)
	}
	return out
}

// assetCandidates returns official artifact URL first, then public mirror
// prefixes — only for default GitHub asset URLs on HTTPS. Custom AssetURL
// hooks or non-GitHub URLs are fetched directly as given.
func (s *Source) assetCandidates(official string) []string {
	if !strings.HasPrefix(official, "https://github.com/") {
		return []string{official}
	}
	mirrors := s.mirrors()
	if len(mirrors) == 0 {
		return []string{official}
	}
	out := make([]string, 0, len(mirrors)+1)
	out = append(out, official)
	for _, m := range mirrors {
		out = append(out, m+"/"+official)
	}
	return out
}

// sourceTag labels one failed attempt by its host in combined error messages.
func sourceTag(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		return u.Host
	}
	return rawURL
}
