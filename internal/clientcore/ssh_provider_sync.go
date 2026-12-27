package clientcore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
	_ "modernc.org/sqlite"
)

// SSHProviderSyncOptions controls copying provider definitions from the
// previously active Server to a newly SSH-paired Server. Providers that
// already exist on the target (same ID) are always left untouched.
type SSHProviderSyncOptions struct {
	// CandidateLocalStateDirs are candidate local state directories to check
	// for the SOURCE server. A directory is used to read provider API keys
	// ONLY when its server.json fingerprint equals SourcePin and its
	// artemisd.db is a regular file; empty dirs or mismatches are ignored.
	CandidateLocalStateDirs []string
	SourcePin               string // canonical sha256:<hex> pin of the source Server
	CopyDefaultModel        bool   // copy global default model when target has none
}

// SSHProviderSyncItem describes one newly created provider on the target.
type SSHProviderSyncItem struct {
	ID       string
	Name     string
	NeedsKey bool // provider requires auth and still has no key configured on target
}

// SSHProviderSyncReport summarizes a sync run. It NEVER carries key values.
type SSHProviderSyncReport struct {
	Created         int
	SkippedExisting int
	KeysCopied      int
	DefaultModelSet string
	LocalKeysUsed   bool
	Items           []SSHProviderSyncItem
}

// SSHCurrentRelayURL reads a Server's configured relay service URL from its
// redacted global config (values.relay.url); never reads the token.
func SSHCurrentRelayURL(ctx context.Context, conn *clientkit.Connection) string {
	if conn == nil {
		return ""
	}
	cfg, err := conn.Config(ctx)
	if err != nil || cfg == nil {
		return ""
	}
	raw, ok := cfg.Values["relay"]
	if !ok || len(raw) == 0 {
		return ""
	}
	var relay struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal([]byte(raw), &relay); err != nil {
		return ""
	}
	return strings.TrimSpace(relay.URL)
}

// ResolveSSHLocalSourceStateDir returns the first candidate directory whose
// server.json fingerprint matches sourcePin and which holds a regular
// artemisd.db, or "" when none qualifies. It never opens the database or reads
// any secret value.
func ResolveSSHLocalSourceStateDir(candidates []string, sourcePin string) string {
	pinBytes, err := ParsePin(strings.TrimSpace(sourcePin))
	if err != nil {
		return ""
	}
	for _, dir := range candidates {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, "server.json")) // bounded small file check below
		if err != nil || len(raw) > 16<<10 {
			continue
		}
		var disc struct {
			Fingerprint string `json:"fingerprint"`
		}
		if err := json.Unmarshal(raw, &disc); err != nil {
			continue
		}
		fpBytes, err := ParsePin(disc.Fingerprint)
		if err != nil || fpBytes != pinBytes {
			continue
		}
		info, err := os.Stat(filepath.Join(dir, "artemisd.db"))
		if err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return dir
		}
	}
	return ""
}

// CountSSHLocalSourceKeys counts provider API key rows in the verified local
// source database matching the given provider IDs (for confirm copy only).
func CountSSHLocalSourceKeys(stateDir string, providerIDs []string) int {
	if stateDir == "" || len(providerIDs) == 0 {
		return 0
	}
	ids := make(map[string]bool, len(providerIDs))
	for _, id := range providerIDs {
		ids[id] = true
	}
	keys, err := readSSHLocalProviderKeys(context.Background(), filepath.Join(stateDir, "artemisd.db"), ids)
	if err != nil {
		return 0
	}
	n := len(keys)
	for k := range keys {
		delete(keys, k) // drop map references promptly
	}
	return n
}

func readSSHLocalProviderKeys(ctx context.Context, dbPath string, wanted map[string]bool) (map[string]string, error) {
	db, err := sql.Open("sqlite", sqliteReadOnlyDSN(dbPath))
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, "SELECT id, value FROM credentials WHERE scope = 'providers' LIMIT 512")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]string)
	for rows.Next() {
		var id, value string
		if err := rows.Scan(&id, &value); err != nil {
			return nil, err
		}
		if wanted[id] && value != "" && len(value) <= 64<<10 {
			out[id] = value
		} else {
			value = ""
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// SyncSSHProviders copies missing global configured providers (and their
// config-defined model overlays) from src to dst. Existing target providers
// are never modified, and existing target credentials are never overwritten.
// When the source is verifiably local (SourcePin matches a candidate state
// dir's server.json), matching API keys are read from that local SQLite DB
// read-only and written to target over dst's encrypted client connection.
// ctx cancellation aborts promptly; secret values are never logged or stored
// in the report.
func SyncSSHProviders(ctx context.Context, src, dst *clientkit.Connection, opts SSHProviderSyncOptions) (*SSHProviderSyncReport, error) {
	if src == nil || dst == nil {
		return nil, errors.New("source and target connections are required")
	}
	rep := &SSHProviderSyncReport{}
	srcList, err := src.Providers(ctx)
	if err != nil {
		return nil, err
	}
	dstList, err := dst.Providers(ctx)
	if err != nil {
		return nil, err
	}
	existing := make(map[string]bool, len(dstList.Providers))
	for _, p := range dstList.Providers {
		existing[p.ID] = true
	}

	type candidate struct {
		id     string
		name   string
		authTy string
	}
	var todo []candidate
	wantIDs := make(map[string]bool)
	for _, sum := range srcList.Providers {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if sum.Source.Or("") != "configured" {
			continue // never copy project-scoped providers to global target config
		}
		id := sum.ID
		if existing[id] {
			rep.SkippedExisting++
			continue
		}
		doc, err := src.ProviderDocument(ctx, id)
		if err != nil {
			return nil, err
		}
		if doc.Source != protocol.ProviderDocumentSourceConfigured {
			rep.SkippedExisting++
			continue
		}
		wantIDs[id] = true
		name := doc.Provider.Name.Or(id)
		if strings.TrimSpace(name) == "" {
			name = id
		}
		todo = append(todo, candidate{id: id, name: name, authTy: doc.Provider.Auth.Type})
	}

	// Verify and read local keys BEFORE creating anything so LocalKeysUsed is
	// known up front and key values stay confined to this worker scope.
	localDir := ResolveSSHLocalSourceStateDir(opts.CandidateLocalStateDirs, opts.SourcePin)
	var localKeys map[string]string
	if localDir != "" && len(wantIDs) > 0 {
		keys, kErr := readSSHLocalProviderKeys(ctx, filepath.Join(localDir, "artemisd.db"), wantIDs)
		if kErr == nil {
			localKeys = keys
			rep.LocalKeysUsed = true
		}
	}
	defer func() {
		for k := range localKeys {
			localKeys[k] = ""
			delete(localKeys, k)
		}
	}()

	cfg, err := dst.Config(ctx)
	if err != nil {
		return nil, err
	}
	baseRev := cfg.Revision
	createdIDs := make([]string, 0, len(todo))
	for _, c := range todo {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		doc, err := src.ProviderDocument(ctx, c.id)
		if err != nil {
			return nil, err
		}
		in := clientkit.ProviderWriteInput{
			Name:     doc.Provider.Name.Or(""),
			Protocol: doc.Provider.Protocol,
			BaseURL:  doc.Provider.BaseURL,
			AuthType: doc.Provider.Auth.Type,
			AuthEnv:  append([]string(nil), doc.Provider.Auth.Env...),
			Disabled: doc.Provider.Disabled,
		}
		if in.AuthType == "value" {
			in.AuthType = "store"
		}
		outDoc, createErr := createWithRevisionRetry(ctx, dst, c.id, &in, baseRev, func(r string) {
			baseRev = r
		})
		if createErr != nil {
			var apiErr *clientkit.APIError
			if errors.As(createErr, &apiErr) && apiErr.Status == http.StatusConflict {
				rep.SkippedExisting++
				continue
			}
			return nil, createErr
		}
		baseRev = outDoc.Revision

		// Copy config-defined model overlays only (catalog models resolve on
		// their own once the provider exists on the target).
		if mlist, mErr := src.ProviderModels(ctx, c.id); mErr == nil {
			for _, m := range mlist.Models {
				if m.Source != protocol.ProviderModelSourceConfig {
					continue
				}
				if err := syncOneModel(ctx, dst, c.id, m, &baseRev); err != nil {
					return nil, err
				}
			}
		}

		if key, ok := localKeys[c.id]; ok {
			if c.authTy != "none" {
				if sErr := dst.StoreProviderCredential(ctx, c.id, key); sErr == nil {
					rep.KeysCopied++
				}
				delete(localKeys, c.id)
			}
		}
		rep.Created++
		createdIDs = append(createdIDs, c.id)
	}

	// Refresh target provider list once to compute accurate NeedsKey flags
	// from the server's own auth resolution.
	afterList, err := dst.Providers(ctx)
	if err != nil {
		return nil, err
	}
	summaryByID := make(map[string]protocol.ProviderSummary, len(afterList.Providers))
	for _, p := range afterList.Providers {
		summaryByID[p.ID] = p
	}
	createdSet := make(map[string]bool, len(createdIDs))
	for _, id := range createdIDs {
		createdSet[id] = true
	}
	for _, c := range todo {
		if !createdSet[c.id] {
			continue
		}
		item := SSHProviderSyncItem{ID: c.id, Name: c.name}
		if c.authTy != "none" {
			sum, ok := summaryByID[c.id]
			if !ok || !sum.Auth.Configured {
				item.NeedsKey = true
			}
		}
		rep.Items = append(rep.Items, item)
	}

	if opts.CopyDefaultModel {
		if srcCfg, sErr := src.Config(ctx); sErr == nil {
			var model string
			if raw, ok := srcCfg.Values["model"]; ok {
				_ = json.Unmarshal([]byte(raw), &model)
			}
			model = strings.TrimSpace(model)
			if model != "" {
				var dstModel string
				if dstCfg, dErr := dst.Config(ctx); dErr == nil {
					if raw, ok := dstCfg.Values["model"]; ok {
						_ = json.Unmarshal([]byte(raw), &dstModel)
					}
				}
				if strings.TrimSpace(dstModel) == "" {
					m := model
					if _, pErr := dst.PatchConfigValues(ctx, clientkit.ConfigPatchValues{Model: &m}); pErr == nil {
						rep.DefaultModelSet = model
					}
				}
			}
		}
	}
	return rep, nil
}

func createWithRevisionRetry(ctx context.Context, dst *clientkit.Connection, id string, in *clientkit.ProviderWriteInput, baseRev string, setRev func(string)) (*protocol.ProviderDocument, error) {
	for attempt := 0; attempt < 2; attempt++ {
		inCopy := *in
		inCopy.BaseRevision = baseRev
		doc, err := dst.CreateProviderInput(ctx, id, inCopy)
		if err == nil {
			return doc, nil
		}
		var apiErr *clientkit.APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict {
			if cfg, cErr := dst.Config(ctx); cErr == nil {
				baseRev = cfg.Revision
				setRev(baseRev)
			}
			continue
		}
		return nil, err
	}
	return nil, errors.New("provider create conflicted twice")
}

func syncOneModel(ctx context.Context, dst *clientkit.Connection, providerID string, m protocol.ProviderModel, baseRev *string) error {
	in := clientkit.ProviderModelInput{
		BaseRevision: *baseRev,
		ModelID:      m.ID,
		Context:      m.Context,
		MaxOutput:    m.MaxOutput,
		Tools:        m.Tools,
		Input:        append([]string(nil), m.Input...),
		Reasoning:    m.Reasoning,
	}
	for _, v := range m.Variants {
		vi := clientkit.ProviderModelVariantInput{ID: v.ID}
		if v.Settings.Set {
			if r, ok := v.Settings.Value.ReasoningEffort.Get(); ok {
				vi.ReasoningEffort = r
			}
			if t, ok := v.Settings.Value.Thinking.Get(); ok {
				vi.Thinking = string(t)
			}
			if b, ok := v.Settings.Value.ThinkingBudgetTokens.Get(); ok {
				vi.ThinkingBudgetTokens = b
			}
		}
		in.Variants = append(in.Variants, vi)
	}
	for attempt := 0; attempt < 2; attempt++ {
		in.BaseRevision = *baseRev
		out, err := dst.PutProviderModelInput(ctx, providerID, in)
		if err == nil {
			*baseRev = out.Revision
			return nil
		}
		var apiErr *clientkit.APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict {
			if cfg, cErr := dst.Config(ctx); cErr == nil {
				*baseRev = cfg.Revision
			}
			continue
		}
		return err
	}
	return errors.New("model create conflicted twice")
}

// SaveSSHProviderSyncKeys stores user-entered API keys on the target server
// for providers that still lacked one, skipping blank inputs. Values are
// cleared from the map as they are written and never logged.
func SaveSSHProviderSyncKeys(ctx context.Context, dst *clientkit.Connection, values map[string]string) (int, error) {
	saved := 0
	for id, value := range values {
		if ctx.Err() != nil {
			return saved, ctx.Err()
		}
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			delete(values, id)
			continue
		}
		err := dst.StoreProviderCredential(ctx, id, trimmed)
		delete(values, id)
		if err != nil {
			return saved, err
		}
		saved++
	}
	return saved, nil
}

// SSHRelayEnrollStoreKey derives the client TokenStore key for a relay URL's
// remembered enrollment key (URL string never lands raw inside the key name).
func SSHRelayEnrollStoreKey(normRelayURL string) string {
	sum := sha256.Sum256([]byte(normRelayURL))
	return "relay-enroll-" + hex.EncodeToString(sum[:])
}

// InspectSSHProviderSync counts configured global source providers and how
// many matching API keys exist in a verified local source DB (0 keys when the
// source is remote or DB unverifiable). Runs on a worker goroutine.
func InspectSSHProviderSync(ctx context.Context, src *clientkit.Connection, opts SSHProviderSyncOptions) (int, int, error) {
	if src == nil {
		return 0, 0, errors.New("source connection is required")
	}
	list, err := src.Providers(ctx)
	if err != nil {
		return 0, 0, err
	}
	ids := make([]string, 0, len(list.Providers))
	for _, p := range list.Providers {
		if p.Source.Or("") == "configured" {
			ids = append(ids, p.ID)
		}
	}
	dir := ResolveSSHLocalSourceStateDir(opts.CandidateLocalStateDirs, opts.SourcePin)
	return len(ids), CountSSHLocalSourceKeys(dir, ids), nil
}

// sqliteReadOnlyDSN builds a cross-platform file: URI DSN matching
// internal/state's read-only opener (forward slashes on every OS, leading
// slash before Windows volume letters so file:///C:/... is produced).
func sqliteReadOnlyDSN(path string) string {
	q := url.Values{}
	q.Set("mode", "ro")
	q.Set("_pragma", "query_only(1)")
	uPath := strings.ReplaceAll(path, `\`, "/")
	if !strings.HasPrefix(uPath, "/") {
		uPath = "/" + uPath
	}
	u := url.URL{Scheme: "file", Path: uPath, RawQuery: q.Encode()}
	return u.String()
}
