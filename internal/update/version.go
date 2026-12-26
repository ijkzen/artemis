package update

import (
	"strings"
)

// NormalizeVersion strips surrounding whitespace and a leading "v", and drops
// a "+build" metadata suffix (build metadata never affects precedence).
func NormalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexByte(v, '+'); i >= 0 {
		v = v[:i]
	}
	return v
}

// IsDevVersion reports whether v is an untagged/development version such as
// 0.0.0-dev+hash, which must never silently auto-update over a release.
func IsDevVersion(v string) bool {
	n := strings.ToLower(strings.TrimSpace(v))
	return strings.Contains(n, "dev") || !validSemver(n)
}

func validSemver(v string) bool {
	v = NormalizeVersion(v)
	core := v
	if i := strings.IndexByte(v, '-'); i >= 0 {
		core = v[:i]
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if !isDecimal(p) || (len(p) > 1 && p[0] == '0') {
			return false
		}
	}
	if i := strings.IndexByte(v, '-'); i >= 0 {
		pre := v[i+1:]
		for _, id := range strings.Split(pre, ".") {
			if id == "" {
				return false
			}
			if isDecimal(id) && len(id) > 1 && id[0] == '0' {
				return false
			}
			for _, r := range id {
				if !isPreIdentChar(r) {
					return false
				}
			}
		}
	}
	return true
}

func isPreIdentChar(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-'
}

func isDecimal(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Compare compares two semantic versions by precedence: -1, 0, or 1.
// Build metadata and a leading "v" are ignored; malformed inputs compare
// deterministically as strings so callers never crash, but callers MUST gate
// candidate versions with IsDevVersion/Validate first.
func Compare(a, b string) int {
	na, nb := NormalizeVersion(a), NormalizeVersion(b)
	if !validSemver(na) || !validSemver(nb) {
		return strings.Compare(na, nb)
	}
	acore, apre, _ := strings.Cut(na, "-")
	bcore, bpre, _ := strings.Cut(nb, "-")
	af, bf := strings.Split(acore, "."), strings.Split(bcore, ".")
	for i := 0; i < 3; i++ {
		if c := compareDecimal(af[i], bf[i]); c != 0 {
			return c
		}
	}
	switch {
	case apre == bpre:
		return 0
	case apre == "":
		return 1 // release is higher than any prerelease of it
	case bpre == "":
		return -1
	}
	ai, bi := strings.Split(apre, "."), strings.Split(bpre, ".")
	for i := 0; i < len(ai) && i < len(bi); i++ {
		x, y := ai[i], bi[i]
		if x == y {
			continue
		}
		xn, yn := isDecimal(x), isDecimal(y)
		switch {
		case xn && yn:
			return compareDecimal(x, y)
		case xn:
			return -1 // numeric identifiers have lower precedence than alphanumeric
		case yn:
			return 1
		default:
			return strings.Compare(x, y)
		}
	}
	switch {
	case len(ai) < len(bi):
		return -1
	case len(ai) > len(bi):
		return 1
	}
	return 0
}

func compareDecimal(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}
