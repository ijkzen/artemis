package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/config"
)

// Local runtime identifiers.
const (
	RuntimeOllama   = "ollama"
	RuntimeLMStudio = "lmstudio"
	RuntimeVLLM     = "vllm"
)

// Local discovery bounds from the provider-layer decision.
const (
	defaultDiscoveryTimeout = 10 * time.Second
	maxDiscoveryModels      = 1_000
	maxListingBytes         = 2 << 20
	maxShowBytes            = 1 << 20
	discoveryConcurrency    = 4
	minLocalOutput          = 1_024
	maxLocalOutput          = 8_192
)

// DiscoveryOptions configures local runtime probing.
type DiscoveryOptions struct {
	Logger     *slog.Logger
	Now        func() time.Time
	Getenv     func(string) string
	HTTPClient *http.Client
	// Endpoints overrides a built-in loopback endpoint by provider ID.
	Endpoints map[string]string
	// Timeout bounds one provider's probe. Zero uses ten seconds.
	Timeout time.Duration
}

// DiscoveredModel is one model a local runtime reported.
type DiscoveredModel struct {
	ID          string
	Name        string
	Context     int64
	OutputLimit int64
	Tools       bool
	Vision      bool
	Thinking    bool
}

// InventoryEntry is one provider's last successful inventory plus the
// diagnostic of the latest failed probe.
type InventoryEntry struct {
	ProviderID  string
	Name        string
	BaseURL     string
	Models      []DiscoveredModel
	LastError   string
	LastSuccess time.Time
}

// DiscoveryReport is one probe's outcome.
type DiscoveryReport struct {
	Providers []InventoryEntry
	Failed    int
}

// Discovery probes Ollama, LM Studio, and vLLM. It only ever contacts the
// three loopback defaults and explicitly configured endpoints.
type Discovery struct {
	opts DiscoveryOptions

	mu      sync.Mutex
	entries map[string]InventoryEntry
}

type localRuntime struct {
	id      string
	name    string
	baseURL string
	kind    string
}

// NewDiscovery builds a prober over the three loopback defaults.
func NewDiscovery(opts DiscoveryOptions) *Discovery {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Getenv == nil {
		opts.Getenv = func(string) string { return "" }
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultDiscoveryTimeout
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: opts.Timeout}
	}
	discovery := &Discovery{opts: opts, entries: map[string]InventoryEntry{}}
	for _, runtime := range defaultRuntimes() {
		entry := InventoryEntry{ProviderID: runtime.id, Name: runtime.name, BaseURL: runtime.baseURL}
		if override := opts.Endpoints[runtime.id]; override != "" {
			entry.BaseURL = override
		}
		discovery.entries[runtime.id] = entry
	}
	return discovery
}

// SetEndpoints applies configured loopback endpoints. An entry naming a
// built-in runtime replaces its default address.
func (d *Discovery) SetEndpoints(endpoints map[string]string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, baseURL := range endpoints {
		entry, ok := d.entries[id]
		if !ok || baseURL == "" {
			continue
		}
		entry.BaseURL = baseURL
		d.entries[id] = entry
	}
}

// Inventory returns the last successful inventory in stable provider order.
func (d *Discovery) Inventory() []InventoryEntry {
	d.mu.Lock()
	defer d.mu.Unlock()
	ids := make([]string, 0, len(d.entries))
	for id := range d.entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]InventoryEntry, 0, len(ids))
	for _, id := range ids {
		entry := d.entries[id]
		entry.Models = append([]DiscoveredModel(nil), entry.Models...)
		out = append(out, entry)
	}
	return out
}

// Report returns the last probe outcome without contacting any runtime.
func (d *Discovery) Report() DiscoveryReport {
	inventory := d.Inventory()
	report := DiscoveryReport{Providers: inventory}
	for _, entry := range inventory {
		if entry.LastError != "" {
			report.Failed++
		}
	}
	return report
}

// Probe contacts every local runtime concurrently, bounded to four at once.
// A failed runtime keeps the previous inventory and records LastError; it
// never clears models that were discovered earlier.
func (d *Discovery) Probe(ctx context.Context) (DiscoveryReport, error) {
	d.mu.Lock()
	runtimes := make([]localRuntime, 0, len(d.entries))
	for id, entry := range d.entries {
		runtimes = append(runtimes, localRuntime{
			id: id, name: entry.Name, baseURL: entry.BaseURL, kind: id,
		})
	}
	d.mu.Unlock()
	sort.Slice(runtimes, func(i, j int) bool { return runtimes[i].id < runtimes[j].id })

	sem := make(chan struct{}, discoveryConcurrency)
	results := make(chan probeResult, len(runtimes))
	var wg sync.WaitGroup
	for _, runtime := range runtimes {
		runtime := runtime
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				results <- probeResult{id: runtime.id, err: ctx.Err()}
				return
			}
			defer func() { <-sem }()
			models, err := d.probeRuntime(ctx, runtime)
			results <- probeResult{id: runtime.id, models: models, err: err}
		}()
	}
	wg.Wait()
	close(results)

	var errs []error
	d.mu.Lock()
	for result := range results {
		entry := d.entries[result.id]
		if result.err != nil {
			entry.LastError = result.err.Error()
			errs = append(errs, fmt.Errorf("%s: %w", result.id, result.err))
			d.opts.Logger.Warn("catalog: local discovery failed; keeping the last inventory",
				"runtime", result.id, "error", result.err)
		} else {
			entry.Models = result.models
			entry.LastError = ""
			entry.LastSuccess = d.opts.Now()
		}
		d.entries[result.id] = entry
	}
	d.mu.Unlock()
	report := d.Report()
	return report, errors.Join(errs...)
}

type probeResult struct {
	id     string
	models []DiscoveredModel
	err    error
}

func defaultRuntimes() []localRuntime {
	return []localRuntime{
		{id: RuntimeOllama, name: "Ollama", baseURL: "http://127.0.0.1:11434", kind: RuntimeOllama},
		{id: RuntimeLMStudio, name: "LM Studio", baseURL: "http://127.0.0.1:1234", kind: RuntimeLMStudio},
		{id: RuntimeVLLM, name: "vLLM", baseURL: "http://127.0.0.1:8000", kind: RuntimeVLLM},
	}
}

func (d *Discovery) probeRuntime(ctx context.Context, runtime localRuntime) ([]DiscoveredModel, error) {
	ctx, cancel := context.WithTimeout(ctx, d.opts.Timeout)
	defer cancel()
	switch runtime.kind {
	case RuntimeOllama:
		return d.probeOllama(ctx, runtime.baseURL)
	case RuntimeLMStudio:
		return d.probeLMStudio(ctx, runtime.baseURL)
	case RuntimeVLLM:
		return d.probeVLLM(ctx, runtime.baseURL)
	default:
		return nil, fmt.Errorf("unknown local runtime")
	}
}

// probeOllama reads /api/tags, then /api/show for each model. Models without
// the completion capability are skipped.
func (d *Discovery) probeOllama(ctx context.Context, baseURL string) ([]DiscoveredModel, error) {
	base := strings.TrimSuffix(baseURL, "/v1")
	var tags struct {
		Models []struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if err := d.getJSON(ctx, base+"/api/tags", maxListingBytes, &tags); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := make([]DiscoveredModel, 0, len(tags.Models))
	for _, tag := range tags.Models {
		if len(out) >= maxDiscoveryModels {
			break
		}
		name := tag.Name
		if name == "" {
			name = tag.Model
		}
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		var show struct {
			Capabilities []string       `json:"capabilities"`
			ModelInfo    map[string]any `json:"model_info"`
		}
		payload, _ := json.Marshal(map[string]string{"model": name})
		if err := d.postJSON(ctx, base+"/api/show", payload, maxShowBytes, &show); err != nil {
			continue
		}
		capabilities := map[string]bool{}
		for _, capability := range show.Capabilities {
			capabilities[capability] = true
		}
		if len(show.Capabilities) > 0 && !capabilities["completion"] {
			continue
		}
		// The runtime keeps its raw name for the /api/show request; the
		// inventory carries the sanitized, bounded form.
		model := DiscoveredModel{
			ID:       bounded(name),
			Name:     bounded(name),
			Tools:    capabilities["tools"],
			Vision:   capabilities["vision"],
			Thinking: capabilities["thinking"],
		}
		for key, value := range show.ModelInfo {
			if !strings.HasSuffix(key, ".context_length") {
				continue
			}
			number, ok := asInt(value)
			if ok && number > model.Context {
				model.Context = number
			}
		}
		model.OutputLimit = clampLocalOutput(model.Context / 4)
		out = append(out, model)
	}
	return out, nil
}

// probeLMStudio reads the native /api/v1/models listing, falling back to the
// OpenAI-compatible /v1/models listing.
func (d *Discovery) probeLMStudio(ctx context.Context, baseURL string) ([]DiscoveredModel, error) {
	base := strings.TrimSuffix(baseURL, "/v1")
	var native struct {
		Models []struct {
			Key              string   `json:"key"`
			ID               string   `json:"id"`
			DisplayName      string   `json:"display_name"`
			Type             string   `json:"type"`
			MaxContextLength int64    `json:"max_context_length"`
			Capabilities     []string `json:"capabilities"`
		} `json:"models"`
	}
	if err := d.getJSON(ctx, base+"/api/v1/models", maxListingBytes, &native); err != nil {
		var compatible struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if compatibleErr := d.getJSON(ctx, baseURL+"/models", maxListingBytes, &compatible); compatibleErr != nil {
			return nil, err
		}
		out := make([]DiscoveredModel, 0, len(compatible.Data))
		for _, item := range compatible.Data {
			id := bounded(item.ID)
			if id == "" {
				continue
			}
			output := clampLocalOutput(defaultOutputLimit)
			out = append(out, DiscoveredModel{ID: id, Name: id, OutputLimit: output})
			if len(out) >= maxDiscoveryModels {
				break
			}
		}
		return out, nil
	}
	out := make([]DiscoveredModel, 0, len(native.Models))
	for _, item := range native.Models {
		if len(out) >= maxDiscoveryModels {
			break
		}
		id := item.Key
		if id == "" {
			id = item.ID
		}
		if id == "" {
			continue
		}
		if item.Type != "" && item.Type != "llm" && item.Type != "vlm" {
			continue
		}
		capabilities := map[string]bool{}
		for _, capability := range item.Capabilities {
			capabilities[capability] = true
		}
		model := DiscoveredModel{
			ID:          bounded(id),
			Name:        bounded(item.DisplayName),
			Context:     item.MaxContextLength,
			OutputLimit: clampLocalOutput(defaultOutputLimit),
			Tools:       capabilities["tool_use"] || capabilities["tools"],
			Vision:      item.Type == "vlm" || capabilities["vision"],
		}
		if model.Name == "" {
			model.Name = bounded(id)
		}
		out = append(out, model)
	}
	return out, nil
}

// probeVLLM requires /health and reads /v1/models. Server flags are not
// discoverable, so tools stay false and modalities stay text-only.
func (d *Discovery) probeVLLM(ctx context.Context, baseURL string) ([]DiscoveredModel, error) {
	base := strings.TrimSuffix(baseURL, "/v1")
	health, err := d.get(ctx, base+"/health")
	if err != nil {
		return nil, err
	}
	_ = health
	var listing struct {
		Data []struct {
			ID          string `json:"id"`
			Owner       string `json:"owned_by"`
			MaxModelLen int64  `json:"max_model_len"`
		} `json:"data"`
	}
	if err := d.getJSON(ctx, base+"/v1/models", maxListingBytes, &listing); err != nil {
		return nil, err
	}
	hasVLLMOwner := false
	for _, item := range listing.Data {
		if item.Owner != "" {
			hasVLLMOwner = true
			break
		}
	}
	out := make([]DiscoveredModel, 0, len(listing.Data))
	for _, item := range listing.Data {
		if len(out) >= maxDiscoveryModels {
			break
		}
		if item.ID == "" {
			continue
		}
		if hasVLLMOwner && item.Owner != "" && item.Owner != "vllm" {
			continue
		}
		model := DiscoveredModel{
			ID:          bounded(item.ID),
			Name:        bounded(item.ID),
			Context:     item.MaxModelLen,
			OutputLimit: clampLocalOutput(defaultOutputLimit),
		}
		out = append(out, model)
	}
	return out, nil
}

func (d *Discovery) get(ctx context.Context, endpoint string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	response, err := d.opts.HTTPClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("local runtime answered %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxListingBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxListingBytes {
		return nil, fmt.Errorf("local runtime response exceeds the %d byte cap", maxListingBytes)
	}
	return body, nil
}

func (d *Discovery) getJSON(ctx context.Context, endpoint string, limit int64, target any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	response, err := d.opts.HTTPClient.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("local runtime answered %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(body)) > limit {
		return fmt.Errorf("local runtime response exceeds the %d byte cap", limit)
	}
	if err := json.Unmarshal(body, target); err != nil {
		return fmt.Errorf("local runtime answered invalid JSON")
	}
	return nil
}

func (d *Discovery) postJSON(ctx context.Context, endpoint string, payload []byte, limit int64, target any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := d.opts.HTTPClient.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("local runtime answered %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(body)) > limit {
		return fmt.Errorf("local runtime response exceeds the %d byte cap", limit)
	}
	if err := json.Unmarshal(body, target); err != nil {
		return fmt.Errorf("local runtime answered invalid JSON")
	}
	return nil
}

func clampLocalOutput(value int64) int64 {
	if value < minLocalOutput {
		return minLocalOutput
	}
	if value > maxLocalOutput {
		return maxLocalOutput
	}
	return value
}

// endpointsFromConfig maps configured loopback providers onto the built-in
// runtime IDs. It never scans the network.
func endpointsFromConfig(providers map[string]config.Provider) map[string]string {
	out := map[string]string{}
	for id, entry := range providers {
		switch id {
		case RuntimeOllama, RuntimeLMStudio, RuntimeVLLM:
			if entry.BaseURL != "" && loopbackURL(entry.BaseURL) {
				out[id] = entry.BaseURL
			}
		}
	}
	return out
}

func loopbackURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return false
	}
	host := parsed.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
