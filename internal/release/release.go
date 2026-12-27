// Package release builds and verifies Artemis release files locally: the
// macOS .app tar.gz layout MyGo's installer consumes, the canonical signed
// artemis-release.json, detached signature, and SHA256SUMS.txt.
package release

import (
	"archive/tar"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/update"
)

const (
	// PrivateKeyName and PublicKeyName are the key filenames inside the key dir.
	PrivateKeyName = "update.key"
	PublicKeyName  = "update.pub"
	// SHA256SumsName is the standard checksum manifest filename.
	SHA256SumsName = "SHA256SUMS.txt"
)

// EnsureKeyPair loads or generates an Ed25519 key pair in dir (0700). An
// existing .pub that disagrees with the private key fails closed rather than
// silently rotating or pairing a mismatched public key with signing.
func EnsureKeyPair(dir string) (pubB64, privPath string, err error) {
	if dir == "" {
		return "", "", errors.New("release key directory is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", fmt.Errorf("create release key dir: %w", err)
	}
	privPath = filepath.Join(dir, PrivateKeyName)
	pubPath := filepath.Join(dir, PublicKeyName)

	var pub ed25519.PublicKey
	if _, statErr := os.Stat(privPath); statErr == nil {
		priv, lerr := loadPrivate(privPath)
		if lerr != nil {
			return "", "", lerr
		}
		pub = priv.Public().(ed25519.PublicKey)
	} else {
		pubGen, privGen, gerr := update.GenerateKeyPair()
		if gerr != nil {
			return "", "", gerr
		}
		if werr := os.WriteFile(privPath, []byte(privGen+"\n"), 0o600); werr != nil {
			return "", "", fmt.Errorf("write release private key: %w", werr)
		}
		if cerr := os.Chmod(privPath, 0o600); cerr != nil {
			return "", "", cerr
		}
		pub, err = update.ParsePublicKey(pubGen)
		if err != nil {
			return "", "", err
		}
	}
	pubB64 = base64.StdEncoding.EncodeToString(pub)
	wantPubText := pubB64 + "\n"
	if existing, rerr := os.ReadFile(pubPath); rerr == nil {
		if strings.TrimSpace(string(existing)) != pubB64 {
			return "", "", fmt.Errorf("%s does not match %s: refusing to mix keys", pubPath, privPath)
		}
	} else if os.IsNotExist(rerr) {
		if werr := os.WriteFile(pubPath, []byte(wantPubText), 0o644); werr != nil {
			return "", "", werr
		}
	} else {
		return "", "", rerr
	}
	return pubB64, privPath, nil
}

func loadPrivate(path string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read release private key: %w", err)
	}
	priv, err := update.ParsePrivateKey(string(data))
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(path); err == nil && st.Mode().Perm()&0o077 != 0 {
			return nil, fmt.Errorf("release private key %s permissions too open (run chmod 600 %s)", path, path)
		}
	}
	return priv, nil
}

// PublicKeyFromPrivateFile derives the base64 public key from a private key
// file (0600), guaranteeing signing and embedded verification keys agree.
func PublicKeyFromPrivateFile(path string) (string, error) {
	priv, err := loadPrivate(path)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey)), nil
}

// ResolvePublicKey accepts either a base64 public key literal or a path to a
// file holding it, and returns the base64 literal.
func ResolvePublicKey(arg string) (string, error) {
	if data, err := os.ReadFile(arg); err == nil {
		v := strings.TrimSpace(string(data))
		_, err := update.ParsePublicKey(v)
		return v, err
	}
	_, err := update.ParsePublicKey(arg)
	return strings.TrimSpace(arg), err
}

// WriteAppTarGz writes appDir (an .app bundle directory) as a gzip tar archive
// with a single top-level "<name>.app/" entry and relative paths only. File
// modes and symlinks are preserved; mtimes and ownership are normalized so
// identical bundles pack reproducibly.
func WriteAppTarGz(appDir, outPath string) error {
	appDir = filepath.Clean(appDir)
	rootName := filepath.Base(appDir)
	if !strings.HasSuffix(rootName, ".app") {
		return fmt.Errorf("app path %s is not an .app bundle", appDir)
	}
	if st, err := os.Stat(appDir); err != nil || !st.IsDir() {
		return fmt.Errorf("app bundle %s is not a directory", appDir)
	}
	if err := checkBundleFiles(appDir); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(outPath), ".app-tar-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	keep := false
	defer func() {
		_ = tmp.Close()
		if !keep {
			_ = os.Remove(tmpName)
		}
	}()

	gz, err := gzip.NewWriterLevel(tmp, gzip.BestCompression)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	parent := filepath.Dir(appDir)
	walkErr := filepath.WalkDir(appDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(parent, p)
		if err != nil || strings.HasPrefix(rel, "..") {
			return fmt.Errorf("entry %s outside bundle root", p)
		}
		name := filepath.ToSlash(rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		link := ""
		if info.Mode()&fs.ModeSymlink != 0 {
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		} else if !info.Mode().IsRegular() && !info.IsDir() {
			return fmt.Errorf("unsupported non-regular bundle entry %s", p)
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = name
		if info.IsDir() {
			hdr.Name += "/"
		}
		if runtime.GOOS == "windows" && (info.Mode().IsRegular() || info.IsDir()) {
			hdr.Mode = int64(windowsBundleMode(name, info))
		}
		hdr.ModTime = time.Unix(0, 0).UTC()
		hdr.AccessTime = time.Time{}
		hdr.ChangeTime = time.Time{}
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(tw, f)
			_ = f.Close()
			return copyErr
		}
		return nil
	})
	if walkErr != nil {
		return fmt.Errorf("archive app bundle: %w", walkErr)
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		return err
	}
	if err := os.Chmod(outPath, 0o644); err != nil {
		return err
	}
	keep = true
	return VerifyAppTarGz(outPath)
}

func checkBundleFiles(appDir string) error {
	plist, err := os.Stat(filepath.Join(appDir, "Contents", "Info.plist"))
	if err != nil || !plist.Mode().IsRegular() {
		return errors.New("app bundle is missing Contents/Info.plist")
	}
	exe, err := os.Stat(filepath.Join(appDir, "Contents", "MacOS", "artemis"))
	if err != nil || !exe.Mode().IsRegular() || (runtime.GOOS != "windows" && exe.Mode().Perm()&0o111 == 0) {
		return errors.New("app bundle is missing executable Contents/MacOS/artemis")
	}
	return nil
}

// windowsBundleMode supplies the POSIX modes a macOS app bundle needs when
// packing on Windows, where files carry no Unix permission bits. The archive
// is extracted on macOS, so directories stay searchable (0755), the main
// executable and bundled tools stay executable (0755), and plain resources
// stay readable (0644).
func windowsBundleMode(name string, info fs.FileInfo) os.FileMode {
	if info.IsDir() {
		return 0o755
	}
	rel := ""
	if _, rest, ok := strings.Cut(name, "/"); ok {
		rel = rest
	}
	switch {
	case rel == "Contents/MacOS/artemis" || strings.HasPrefix(rel, "Contents/MacOS/"),
		rel == "Contents/Resources/artemisd",
		rel == "Contents/Resources/rg" || strings.HasPrefix(rel, "Contents/Resources/rg-"):
		return 0o755
	}
	return 0o644
}

// VerifyAppTarGz checks that archive has one top-level .app directory with a
// plist and executable binary, and no absolute or parent-traversing paths.
func VerifyAppTarGz(archive string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open app tar.gz: %w", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	tops := make(map[string]bool)
	var root string
	hasPlist, hasExec := false, false
	count := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read app tar.gz: %w", err)
		}
		if !safeArchiveName(hdr.Name) {
			return fmt.Errorf("unsafe archive entry name %q", hdr.Name)
		}
		trim := strings.TrimSuffix(hdr.Name, "/")
		parts := strings.SplitN(trim, "/", 2)
		tops[parts[0]] = true
		if root == "" {
			root = parts[0]
		}
		if len(parts) == 2 {
			if parts[1] == "Contents/Info.plist" {
				hasPlist = true
			}
			if parts[1] == "Contents/MacOS/artemis" && hdr.FileInfo().Mode().Perm()&0o111 != 0 {
				hasExec = true
			}
		}
		count++
	}
	if count == 0 || len(tops) != 1 || !strings.HasSuffix(root, ".app") {
		return fmt.Errorf("app archive must hold exactly one top-level .app directory, got %v", keysOf(tops))
	}
	if !hasPlist || !hasExec {
		return errors.New("app archive is missing Contents/Info.plist or executable Contents/MacOS/artemis")
	}
	return nil
}

func safeArchiveName(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") {
		return false
	}
	trim := strings.TrimSuffix(name, "/")
	for _, seg := range strings.Split(trim, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	// path.Clean must agree it is already normalized and relative.
	return path.Clean(trim) == trim
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ManifestOptions configures BuildManifest.
type ManifestOptions struct {
	Dir         string
	Version     string // with or without leading v; stored without leading v
	Tag         string // must equal "v" + normalized version
	Channel     string // default "stable"
	Date        string // RFC3339; defaults to now UTC
	Notes       string
	PrivKeyPath string
	// Targets maps target keys (darwin-arm64, linux-amd64, android-arm64-v8a…)
	// to artifact file names inside Dir.
	Targets map[string]string
}

// BuildManifest hashes and signs each mapped target artifact, writes
// artemis-release.json (canonical bytes, signed exactly as written), its
// detached base64 signature file, and SHA256SUMS.txt over the directory.
func BuildManifest(opts ManifestOptions) (*update.Manifest, error) {
	ver := update.NormalizeVersion(opts.Version)
	if update.IsDevVersion(ver) {
		return nil, fmt.Errorf("release version %q is not a release semver", opts.Version)
	}
	if opts.Tag != "v"+ver {
		return nil, fmt.Errorf("tag %q must equal v%s", opts.Tag, ver)
	}
	if len(opts.Targets) == 0 {
		return nil, errors.New("no target artifacts given")
	}
	priv, err := loadPrivate(opts.PrivKeyPath)
	if err != nil {
		return nil, err
	}
	channel := opts.Channel
	if channel == "" {
		channel = "stable"
	}
	date := opts.Date
	if date == "" {
		date = time.Now().UTC().Format(time.RFC3339)
	}
	pub := priv.Public().(ed25519.PublicKey)
	m := update.Manifest{
		Schema:  update.SchemaVersion,
		Version: ver,
		Tag:     opts.Tag,
		Channel: channel,
		Date:    date,
		KeyID:   update.KeyID(pub),
		Notes:   opts.Notes,
	}
	for target, fileName := range opts.Targets {
		if update.TargetKind(target) == "" {
			return nil, fmt.Errorf("unknown target key %q", target)
		}
		if filepath.Base(fileName) != fileName {
			return nil, fmt.Errorf("artifact %q is not a plain filename", fileName)
		}
		p := filepath.Join(opts.Dir, fileName)
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > update.MaxArtifactSize {
			return nil, fmt.Errorf("artifact file %s missing, non-regular, or size invalid", p)
		}
		sum, err := fileSHA256(p)
		if err != nil {
			return nil, err
		}
		m.Artifacts = append(m.Artifacts, update.NewArtifact(target, fileName, st.Size(), sum[:], priv))
	}
	data, sigB64, err := update.SignManifest(m, priv)
	if err != nil {
		return nil, err
	}
	// Write the exact canonical bytes signed; appending anything would break
	// verification against raw file bytes.
	if err := os.WriteFile(filepath.Join(opts.Dir, update.ManifestName), data, 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(opts.Dir, update.SignatureName), []byte(sigB64+"\n"), 0o644); err != nil {
		return nil, err
	}
	if err := WriteSHA256Sums(opts.Dir); err != nil {
		return nil, err
	}
	return &m, nil
}

func fileSHA256(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// WriteSHA256Sums writes conventional "<hex>  <name>" lines for every visible
// regular file in dir except SHA256SUMS.txt itself, sorted by name.
func WriteSHA256Sums(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type sumLine struct{ name, hex string }
	var lines []sumLine
	for _, e := range entries {
		name := e.Name()
		if name == SHA256SumsName || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "-") {
			continue
		}
		if !e.Type().IsRegular() {
			return fmt.Errorf("unexpected non-regular file in release dir: %s", name)
		}
		sum, err := fileSHA256(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		lines = append(lines, sumLine{name, hex.EncodeToString(sum)})
	}
	sort.Slice(lines, func(i, j int) bool { return lines[i].name < lines[j].name })
	var b strings.Builder
	for _, l := range lines {
		fmt.Fprintf(&b, "%s  %s\n", l.hex, l.name)
	}
	return os.WriteFile(filepath.Join(dir, SHA256SumsName), []byte(b.String()), 0o644)
}

// VerifyReleaseDir re-checks manifest signature against pubB64, every
// artifact's size/SHA-256/artifact signature, macOS archive structure, and
// SHA256SUMS.txt consistency. Call before uploading to GitHub.
func VerifyReleaseDir(dir, pubB64 string) (*update.Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, update.ManifestName))
	if err != nil {
		return nil, err
	}
	sig, err := os.ReadFile(filepath.Join(dir, update.SignatureName))
	if err != nil {
		return nil, err
	}
	m, err := update.VerifyManifest(data, string(sig), pubB64)
	if err != nil {
		return nil, err
	}
	sumsData, err := os.ReadFile(filepath.Join(dir, SHA256SumsName))
	if err != nil {
		return nil, err
	}
	sums := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(string(sumsData)), "\n") {
		parts := strings.SplitN(line, "  ", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("malformed SHA256SUMS line %q", line)
		}
		sums[parts[1]] = parts[0]
	}
	for i := range m.Artifacts {
		a := &m.Artifacts[i]
		p := filepath.Join(dir, a.File)
		if err := update.VerifyFile(p, a, pubB64); err != nil {
			return nil, fmt.Errorf("verify artifact %s: %w", a.File, err)
		}
		if sums[a.File] != a.SHA256 {
			return nil, fmt.Errorf("SHA256SUMS mismatch for %s", a.File)
		}
		if a.Kind == update.KindMacOSApp {
			if err := VerifyAppTarGz(p); err != nil {
				return nil, fmt.Errorf("verify macOS archive %s: %w", a.File, err)
			}
		}
	}
	return m, nil
}
