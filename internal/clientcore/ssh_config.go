package clientcore

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// SSHConfigEntry is one concrete (non-wildcard) Host alias from an OpenSSH
// client config file, resolved with OpenSSH first-value-wins semantics.
type SSHConfigEntry struct {
	Alias        string
	HostName     string
	User         string
	Port         int
	IdentityFile string // absolute path on the client, never its contents
	ProxyJump    string // comma-separated ProxyJump value, empty if none
	ProxyCommand string // non-empty when ProxyCommand configured (not "none")
}

// SSHJumpHop is one ProxyJump hop traversed before reaching the target.
// IdentityFile is a local path read on the task worker into memory only.
type SSHJumpHop struct {
	Host         string
	Port         int
	User         string
	IdentityFile string
}

const (
	sshConfigMaxFiles     = 64
	sshConfigMaxDepth     = 8
	sshConfigMaxFileBytes = 1 << 20
	sshConfigMaxAliases   = 2048
)

type sshConfigRule struct {
	patterns []string
	key      string
	value    string
}

type sshConfigLoader struct {
	home      string
	rules     []sshConfigRule
	cands     map[string]bool
	visiting  map[string]bool
	fileCount int
}

// LoadSSHConfigHosts parses an OpenSSH config file (expanding Include
// directives inline relative to their containing file's directory) and
// returns concrete aliases sorted by name. A missing main config file yields
// an empty slice and nil error. Private key files are never opened here.
func LoadSSHConfigHosts(configPath, homeDir string) ([]SSHConfigEntry, error) {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	abs, err := filepath.Abs(configPath)
	if err != nil {
		return nil, err
	}
	l := &sshConfigLoader{
		home: homeDir, cands: map[string]bool{}, visiting: map[string]bool{},
	}
	if err := l.parseFile(abs, 0, nil, false); err != nil {
		if os.IsNotExist(err) {
			return []SSHConfigEntry{}, nil
		}
		return nil, err
	}
	out := make([]SSHConfigEntry, 0, len(l.cands))
	for alias := range l.cands {
		e, ok := l.resolve(alias)
		if ok {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Alias), strings.ToLower(out[j].Alias)
		if a != b {
			return a < b
		}
		return out[i].Alias < out[j].Alias
	})
	return out, nil
}

func (l *sshConfigLoader) parseFile(filePath string, depth int, patterns []string, inMatch bool) error {
	if depth > sshConfigMaxDepth || l.fileCount >= sshConfigMaxFiles {
		return errors.New("ssh config: include depth or file count limit exceeded")
	}
	clean := filepath.Clean(filePath)
	if l.visiting[clean] {
		return nil // active include cycle: skip without recursing
	}
	info, err := os.Stat(clean)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	if info.Size() > sshConfigMaxFileBytes {
		return fmt.Errorf("ssh config: file exceeds 1 MiB")
	}
	f, err := os.Open(clean)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	l.visiting[clean] = true
	l.fileCount++
	defer delete(l.visiting, clean)

	curPatterns := append([]string(nil), patterns...)
	skip := inMatch
	sc := bufio.NewScanner(io.LimitReader(f, sshConfigMaxFileBytes+1))
	sc.Buffer(make([]byte, 4096), sshConfigMaxFileBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		keyword, rest := splitSSHKeyword(line)
		if keyword == "" {
			continue
		}
		switch {
		case strings.EqualFold(keyword, "Host"):
			pats := tokenizeSSHWords(rest)
			curPatterns = append([]string(nil), pats...)
			skip = false
			for _, p := range pats {
				if isConcreteAlias(p) && len(l.cands) < sshConfigMaxAliases {
					l.cands[p] = true
				}
			}
			continue
		case strings.EqualFold(keyword, "Match"):
			curPatterns = nil
			skip = true
			continue
		case strings.EqualFold(keyword, "Include"):
			if skip {
				continue
			}
			if len(curPatterns) == 0 {
				curPatterns = []string{"*"}
			}
			for _, tok := range tokenizeSSHWords(rest) {
				inc := expandHomePath(tok, l.home)
				if !filepath.IsAbs(inc) {
					inc = filepath.Join(filepath.Dir(clean), inc)
				}
				matches, gerr := filepath.Glob(inc)
				if gerr != nil {
					continue
				}
				for _, m := range matches {
					if err := l.parseFile(m, depth+1, curPatterns, false); err != nil {
						return err
					}
				}
			}
			continue
		}
		if skip {
			continue
		}
		if len(curPatterns) == 0 {
			curPatterns = []string{"*"}
		}
		key := strings.ToLower(keyword)
		switch key {
		case "hostname", "user", "port", "identityfile":
			words := tokenizeSSHWords(rest)
			if len(words) == 0 {
				continue
			}
			l.rules = append(l.rules, sshConfigRule{
				patterns: append([]string(nil), curPatterns...), key: key, value: words[0],
			})
		case "proxyjump", "proxycommand":
			words := tokenizeSSHWords(rest)
			if len(words) == 0 {
				continue
			}
			l.rules = append(l.rules, sshConfigRule{
				patterns: append([]string(nil), curPatterns...), key: key, value: strings.Join(words, " "),
			})
		}
	}
	return sc.Err()
}

func isConcreteAlias(p string) bool {
	return p != "" && !strings.ContainsAny(p, "*?!") && !strings.HasPrefix(p, "#")
}

func splitSSHKeyword(line string) (string, string) {
	idx := 0
	for idx < len(line) && line[idx] != ' ' && line[idx] != '\t' && line[idx] != '=' {
		idx++
	}
	keyword := line[:idx]
	rest := strings.TrimSpace(line[idx:])
	if strings.HasPrefix(rest, "=") {
		rest = strings.TrimSpace(rest[1:])
	}
	return keyword, rest
}

func tokenizeSSHWords(s string) []string {
	var out []string
	var b strings.Builder
	inQ := false
	started := false
	flush := func() {
		if started {
			out = append(out, b.String())
			b.Reset()
			started = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' {
			if i+1 < len(s) {
				next := s[i+1]
				// Backslash escapes quote and backslash anywhere, plus
				// whitespace and '#' outside quotes. Before any other byte
				// (e.g. Windows path separators in C:\Users\...\.ssh) it is
				// a literal backslash rather than an escape character.
				if next == '"' || next == '\\' || (!inQ && (next == ' ' || next == '\t' || next == '#')) {
					b.WriteByte(next)
					i++
					started = true
					continue
				}
			}
			b.WriteByte('\\')
			started = true
			continue
		}
		if c == '"' {
			inQ = !inQ
			started = true
			continue
		}
		if !inQ && (c == ' ' || c == '\t') {
			flush()
			continue
		}
		if !inQ && c == '#' && !started {
			break
		}
		b.WriteByte(c)
		started = true
	}
	flush()
	return out
}

func expandHomePath(p, home string) string {
	p = strings.TrimSpace(p)
	p = strings.ReplaceAll(p, "%d", home)
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

func hostPatternMatch(patterns []string, alias string) bool {
	a := strings.ToLower(alias)
	positive := false
	for _, raw := range patterns {
		p := strings.ToLower(strings.TrimSpace(raw))
		neg := strings.HasPrefix(p, "!")
		if neg {
			p = p[1:]
		}
		ok, err := path.Match(p, a)
		if err != nil || !ok {
			continue
		}
		if neg {
			return false
		}
		positive = true
	}
	return positive
}

func (l *sshConfigLoader) resolve(alias string) (SSHConfigEntry, bool) {
	got := map[string]string{}
	for _, rule := range l.rules {
		if !hostPatternMatch(rule.patterns, alias) {
			continue
		}
		if _, exists := got[rule.key]; !exists {
			got[rule.key] = rule.value
		}
	}
	port := 22
	if raw, ok := got["port"]; ok {
		p, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || p < 1 || p > 65535 {
			return SSHConfigEntry{}, false
		}
		port = p
	}
	host := strings.TrimSpace(got["hostname"])
	if host == "" {
		host = alias
	}
	id := ""
	if raw := strings.TrimSpace(got["identityfile"]); raw != "" {
		exp := expandHomePath(raw, l.home)
		if !filepath.IsAbs(exp) {
			exp = filepath.Join(l.home, exp)
		}
		id = filepath.Clean(exp)
	}
	pj := strings.TrimSpace(got["proxyjump"])
	if strings.EqualFold(pj, "none") {
		pj = ""
	}
	pc := strings.TrimSpace(got["proxycommand"])
	if strings.EqualFold(pc, "none") {
		pc = ""
	}
	return SSHConfigEntry{
		Alias: alias, HostName: host, User: strings.TrimSpace(got["user"]),
		Port: port, IdentityFile: id, ProxyJump: pj, ProxyCommand: pc,
	}, true
}

// ResolveSSHProxyJump turns a comma-separated ProxyJump spec into ordered
// hops, enriching aliases with resolved SSHConfigEntry values. Explicit
// user@ or :port in a jump token overrides the alias entry.
func ResolveSSHProxyJump(jumpSpec string, entries []SSHConfigEntry) ([]SSHJumpHop, error) {
	jumpSpec = strings.TrimSpace(jumpSpec)
	if jumpSpec == "" || strings.EqualFold(jumpSpec, "none") {
		return nil, nil
	}
	parts := strings.Split(jumpSpec, ",")
	if len(parts) > 8 {
		return nil, &SSHError{Kind: SSHErrInvalidSpec, Detail: "proxy_jump"}
	}
	byAlias := make(map[string]SSHConfigEntry, len(entries))
	for _, e := range entries {
		byAlias[e.Alias] = e
	}
	hops := make([]SSHJumpHop, 0, len(parts))
	for _, raw := range parts {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			return nil, &SSHError{Kind: SSHErrInvalidSpec, Detail: "proxy_jump"}
		}
		overUser, aliasOrHost, overPort, err := parseJumpToken(tok)
		if err != nil {
			return nil, err
		}
		hop := SSHJumpHop{Host: aliasOrHost, Port: overPort, User: overUser}
		if ent, ok := byAlias[aliasOrHost]; ok {
			if ent.ProxyCommand != "" {
				return nil, &SSHError{Kind: SSHErrProxyCommand}
			}
			hop.Host = ent.HostName
			if overPort == 0 {
				hop.Port = ent.Port
			}
			if overUser == "" {
				hop.User = ent.User
			}
			hop.IdentityFile = ent.IdentityFile
		}
		if hop.Port == 0 {
			hop.Port = 22
		}
		if err := validSSHHost(hop.Host, true); err != nil {
			return nil, &SSHError{Kind: SSHErrInvalidSpec, Detail: "proxy_jump"}
		}
		if hop.User != "" {
			if err := validSSHUser(hop.User); err != nil {
				return nil, &SSHError{Kind: SSHErrInvalidSpec, Detail: "proxy_jump_user"}
			}
		}
		if hop.Port < 1 || hop.Port > 65535 {
			return nil, &SSHError{Kind: SSHErrInvalidSpec, Detail: "proxy_jump_port"}
		}
		hops = append(hops, hop)
	}
	return hops, nil
}

func parseJumpToken(tok string) (user, host string, port int, err error) {
	s := strings.TrimSpace(tok)
	if i := strings.LastIndex(s, "@"); i >= 0 {
		user = strings.TrimSpace(s[:i])
		s = s[i+1:]
	}
	if strings.HasPrefix(s, "[") && strings.Contains(s, "]:") {
		closeIdx := strings.LastIndex(s, "]")
		p, aerr := strconv.Atoi(s[closeIdx+2:])
		if aerr != nil {
			return "", "", 0, &SSHError{Kind: SSHErrInvalidSpec, Detail: "proxy_jump"}
		}
		port = p
		host = strings.TrimPrefix(s[:closeIdx], "[")
	} else if strings.Count(s, ":") == 1 {
		h, ps, _ := strings.Cut(s, ":")
		p, aerr := strconv.Atoi(ps)
		if aerr != nil {
			return "", "", 0, &SSHError{Kind: SSHErrInvalidSpec, Detail: "proxy_jump"}
		}
		port = p
		host = h
	} else {
		host = strings.TrimPrefix(strings.TrimSuffix(s, "]"), "[")
	}
	return user, strings.TrimSpace(host), port, nil
}

// readLocalIdentityFile reads a local private key for a ProxyJump hop into
// memory on the task worker (regular file, 1..64 KiB).
func readLocalIdentityFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 64<<10 {
		return "", errors.New("jump identity file is not a regular key file")
	}
	data, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	if err != nil || len(data) == 0 || len(data) > 64<<10 {
		return "", errors.New("read jump identity failed")
	}
	return string(data), nil
}
