// Command releasetool packs macOS bundles and builds and verifies signed
// Artemis release manifests. All logic lives in internal/release and
// internal/update so tests cover the exact code paths.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ijkzen/artemis/internal/release"
)

type mapFlags []string

func (m *mapFlags) String() string { return strings.Join(*m, ",") }
func (m *mapFlags) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "releasetool: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: releasetool <keygen|pubkey|pack-app|manifest|verify> [flags]")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "keygen":
		fs := flag.NewFlagSet(sub, flag.ContinueOnError)
		dir := fs.String("dir", "", "directory for update.key (0600) and update.pub")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		pubB64, _, err := release.EnsureKeyPair(*dir)
		if err != nil {
			return err
		}
		fmt.Println(pubB64)
		return nil
	case "pubkey":
		fs := flag.NewFlagSet(sub, flag.ContinueOnError)
		keyPath := fs.String("key", "", "path to base64 Ed25519 private key file")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		pub, err := release.PublicKeyFromPrivateFile(*keyPath)
		if err != nil {
			return err
		}
		fmt.Println(pub)
		return nil
	case "pack-app":
		fs := flag.NewFlagSet(sub, flag.ContinueOnError)
		app := fs.String("app", "", "path to Artemis.app")
		out := fs.String("out", "", "output .tar.gz path")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		return release.WriteAppTarGz(*app, *out)
	case "manifest":
		fs := flag.NewFlagSet(sub, flag.ContinueOnError)
		dir := fs.String("dir", "", "release artifact directory")
		ver := fs.String("version", "", "version without leading v")
		tag := fs.String("tag", "", "release tag, e.g. v1.2.0")
		channel := fs.String("channel", "stable", "release channel")
		notesFile := fs.String("notes-file", "", "optional release notes markdown file")
		keyPath := fs.String("key", "", "path to release private key")
		var maps mapFlags
		fs.Var(&maps, "map", "target=filename mapping (repeatable)")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		targets := make(map[string]string, len(maps))
		for _, kv := range maps {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" || v == "" {
				return fmt.Errorf("invalid -map %q (want target=filename)", kv)
			}
			if _, exists := targets[k]; exists {
				return fmt.Errorf("duplicate target in -map: %s", k)
			}
			targets[k] = v
		}
		notes := ""
		if *notesFile != "" {
			data, err := os.ReadFile(*notesFile)
			if err != nil {
				return err
			}
			notes = string(data)
		}
		m, err := release.BuildManifest(release.ManifestOptions{
			Dir: *dir, Version: *ver, Tag: *tag, Channel: *channel,
			Notes: notes, PrivKeyPath: *keyPath, Targets: targets,
		})
		if err != nil {
			return err
		}
		fmt.Printf("wrote signed manifest for %s with %d artifacts\n", m.Version, len(m.Artifacts))
		return nil
	case "verify":
		fs := flag.NewFlagSet(sub, flag.ContinueOnError)
		dir := fs.String("dir", "", "release artifact directory")
		pubArg := fs.String("pub", "", "public key base64 or path to .pub file")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		pub, err := release.ResolvePublicKey(*pubArg)
		if err != nil {
			return err
		}
		m, err := release.VerifyReleaseDir(*dir, pub)
		if err != nil {
			return err
		}
		_, _ = io.WriteString(os.Stdout, fmt.Sprintf("verified release %s (%d artifacts)\n", m.Version, len(m.Artifacts)))
		return nil
	default:
		return fmt.Errorf("unknown subcommand %q", sub)
	}
}
