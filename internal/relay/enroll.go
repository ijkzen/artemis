package relay

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// EnrollmentStoreVersion is the persisted dynamic enrollment store schema
// version. Version 1 is {"version":1,"servers":[{"relay_id":...,
// "name":...,"token_hash":...}]}.
const EnrollmentStoreVersion = 1

const (
	// enrollMaxBodyBytes bounds one enrollment POST body.
	enrollMaxBodyBytes = 16 << 10
	// enrollMaxNameRunes bounds a server display name.
	enrollMaxNameRunes = 64
	// enrollRatePerMinute and enrollRateBurst are the dedicated per-IP
	// enrollment attempt budget, separate from connect attempts.
	enrollRatePerMinute = 20
	enrollRateBurst     = 5
)

// enrollmentStoreFile is the on-disk dynamic enrollment store. Keys are
// snake_case to match the relay config style; the HTTP enrollment API is
// camelCase.
type enrollmentStoreFile struct {
	Version int              `json:"version"`
	Servers []serverEntryRaw `json:"servers"`
}

// enrolledRecord is one validated dynamic enrollment.
type enrolledRecord struct {
	relayID   string
	name      string
	tokenHash [32]byte
}

// enrollmentRuntime is the validated state loaded from the enrollment key
// and store files at startup or Check time.
type enrollmentRuntime struct {
	keyHash    [32]byte
	maxServers int
	servers    []enrolledRecord
}

// loadEnrollmentRuntime validates and loads the enrollment files when the
// config enables enrollment. It doesn't touch the filesystem when enrollment
// is disabled.
func loadEnrollmentRuntime(cfg *Config) (*enrollmentRuntime, error) {
	if cfg.Enrollment == nil {
		return nil, nil
	}
	enrollment := *cfg.Enrollment
	if err := validateEnrollmentConfig(&enrollment); err != nil {
		return nil, err
	}
	keyHash, err := loadEnrollmentKey(enrollment.TokenFile)
	if err != nil {
		return nil, err
	}
	servers, err := loadEnrollmentStore(enrollment.StoreFile, enrollment.MaxServers)
	if err != nil {
		return nil, err
	}
	return &enrollmentRuntime{
		keyHash:    keyHash,
		maxServers: enrollment.MaxServers,
		servers:    servers,
	}, nil
}

// loadEnrollmentKey reads the enrollment bearer key file: a regular file
// closed to group and other, with at least 32 trimmed bytes. Only the
// SHA-256 of the trimmed key enters memory; the key never enters logs.
func loadEnrollmentKey(path string) ([32]byte, error) {
	var hash [32]byte
	info, err := os.Stat(path)
	if err != nil {
		return hash, fmt.Errorf("enrollment: token_file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return hash, fmt.Errorf("enrollment: token_file must be a regular file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return hash, fmt.Errorf("enrollment: token_file must not be accessible by group or other")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return hash, fmt.Errorf("enrollment: token_file: %w", err)
	}
	key := strings.TrimSpace(string(data))
	if len(key) < 32 {
		return hash, fmt.Errorf("enrollment: token_file must hold at least 32 bytes")
	}
	return sha256.Sum256([]byte(key)), nil
}

// loadEnrollmentStore parses and validates the persisted dynamic enrollment
// store. An absent store is fine when its parent directory exists and is
// writable by this process.
func loadEnrollmentStore(path string, maxServers int) ([]enrolledRecord, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := checkStoreParentDir(path); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("enrollment: store_file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("enrollment: store_file must be a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("enrollment: store_file: %w", err)
	}
	var file enrollmentStoreFile
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("enrollment: store_file: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("enrollment: store_file: trailing data after JSON value")
	}
	if file.Version != EnrollmentStoreVersion {
		return nil, fmt.Errorf("enrollment: store_file: version must be %d", EnrollmentStoreVersion)
	}
	if len(file.Servers) > maxServers {
		return nil, fmt.Errorf("enrollment: store_file: %d servers exceed max_servers %d", len(file.Servers), maxServers)
	}
	records := make([]enrolledRecord, 0, len(file.Servers))
	seen := make(map[string]bool, len(file.Servers))
	for i, entry := range file.Servers {
		if !relayproto.ValidRelayID(entry.RelayID) {
			return nil, fmt.Errorf("enrollment: store_file: servers[%d]: invalid relay_id", i)
		}
		if seen[entry.RelayID] {
			return nil, fmt.Errorf("enrollment: store_file: servers[%d]: duplicate relay_id", i)
		}
		seen[entry.RelayID] = true
		hash, err := parseTokenHash(entry.TokenHash)
		if err != nil {
			return nil, fmt.Errorf("enrollment: store_file: servers[%d]: token_hash: %w", i, err)
		}
		name, err := sanitizeEnrollmentName(entry.Name)
		if err != nil {
			return nil, fmt.Errorf("enrollment: store_file: servers[%d]: %w", i, err)
		}
		if name != entry.Name {
			return nil, fmt.Errorf("enrollment: store_file: servers[%d]: name must not have leading or trailing whitespace", i)
		}
		records = append(records, enrolledRecord{relayID: entry.RelayID, name: name, tokenHash: hash})
	}
	return records, nil
}

// checkStoreParentDir requires the store's parent directory to exist and be
// writable by this process. Writability is proven with a create/remove probe
// because permission bits alone don't say whether this process may write.
func checkStoreParentDir(storePath string) error {
	dir := filepath.Dir(storePath)
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("enrollment: store_file parent directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("enrollment: store_file parent %s is not a directory", dir)
	}
	probe, err := os.CreateTemp(dir, ".artemis-relay-check-*")
	if err != nil {
		return fmt.Errorf("enrollment: store_file parent %s is not writable: %w", dir, err)
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return nil
}

// sanitizeEnrollmentName trims a display name and requires it to be at most
// 64 runes with no control characters. Empty names are allowed.
func sanitizeEnrollmentName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", nil
	}
	if utf8.RuneCountInString(trimmed) > enrollMaxNameRunes {
		return "", fmt.Errorf("name must be at most %d characters", enrollMaxNameRunes)
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("name must not contain control characters")
		}
	}
	return trimmed, nil
}

// persistEnrollmentStore atomically writes the dynamic enrollment store: a
// 0600 temp file in the store directory, fsynced, closed, then renamed over
// the destination. The parent directory is created 0700 when missing; the
// directory fsync is best-effort because some platforms refuse directory
// handles.
func persistEnrollmentStore(storePath string, records []enrolledRecord) error {
	dir := filepath.Dir(storePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("enrollment: create store directory: %w", err)
	}
	sorted := append([]enrolledRecord(nil), records...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].relayID < sorted[j].relayID })
	file := enrollmentStoreFile{
		Version: EnrollmentStoreVersion,
		Servers: make([]serverEntryRaw, 0, len(sorted)),
	}
	for _, record := range sorted {
		file.Servers = append(file.Servers, serverEntryRaw{
			RelayID:   record.relayID,
			Name:      record.name,
			TokenHash: "sha256:" + hex.EncodeToString(record.tokenHash[:]),
		})
	}
	data, err := json.Marshal(file)
	if err != nil {
		return fmt.Errorf("enrollment: encode store: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".artemis-relay-enroll-*")
	if err != nil {
		return fmt.Errorf("enrollment: create temp store: %w", err)
	}
	tmpName := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fail(fmt.Errorf("enrollment: secure temp store: %w", err))
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(fmt.Errorf("enrollment: write temp store: %w", err))
	}
	if err := tmp.Sync(); err != nil {
		return fail(fmt.Errorf("enrollment: sync temp store: %w", err))
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("enrollment: close temp store: %w", err)
	}
	if err := os.Rename(tmpName, storePath); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("enrollment: replace store: %w", err)
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// serveEnroll handles POST /v1/enroll: the only non-WebSocket /v1 route. It
// requires the enrollment key bearer, a strict EnrollRequest body, and
// serializes duplicate/capacity checks with persistence and map publication
// under enrollMu.
func (s *Service) serveEnroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		s.writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
		return
	}
	if !s.Ready() {
		s.writeError(w, r, http.StatusServiceUnavailable, relayproto.CodeNotReady, "the relay is starting up")
		return
	}
	if r.Header.Get(relayproto.HeaderVersion) != "1" {
		s.writeError(w, r, http.StatusUpgradeRequired, relayproto.CodeVersionUnsupported,
			"the X-Artemis-Relay-Version major must be 1")
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		s.writeError(w, r, http.StatusForbidden, relayproto.CodeOriginRefused, "browser origins are not accepted")
		return
	}
	if !s.enrollEnabled || s.cfg.Enrollment == nil {
		s.writeError(w, r, http.StatusForbidden, relayproto.CodeEnrollDisabled, "server enrollment is disabled on this relay")
		return
	}
	if !s.enrollLimiter.Allow(clientIP(r, s.ipNets)) {
		s.logger.Warn("relay: enrollment rate limited", "outcome", "rate_limited")
		s.writeError(w, r, http.StatusTooManyRequests, relayproto.CodeRateLimited,
			"too many enrollment attempts; retry later")
		return
	}

	token, ok := bearerToken(r)
	var presented [32]byte
	if ok {
		presented = sha256.Sum256([]byte(token))
	}
	if !ok || !constantTimeEqualsHash(presented, s.enrollKeyHash) {
		s.logger.Warn("relay: enrollment unauthorized", "outcome", "unauthorized")
		s.writeError(w, r, http.StatusUnauthorized, relayproto.CodeEnrollUnauthorized,
			"the enrollment key is missing or incorrect")
		return
	}

	request, err := decodeEnrollRequest(w, r)
	if err != nil {
		s.logger.Info("relay: enrollment request invalid", "outcome", "invalid")
		s.writeError(w, r, http.StatusBadRequest, relayproto.CodeEnrollInvalid, "the enrollment request is invalid")
		return
	}
	if !relayproto.ValidRelayID(request.RelayID) {
		s.logger.Info("relay: enrollment request invalid", "outcome", "invalid")
		s.writeError(w, r, http.StatusBadRequest, relayproto.CodeEnrollInvalid, "the enrollment request is invalid")
		return
	}
	tokenHash, err := parseTokenHash(request.TokenHash)
	if err != nil {
		s.logger.Info("relay: enrollment request invalid", "outcome", "invalid")
		s.writeError(w, r, http.StatusBadRequest, relayproto.CodeEnrollInvalid, "the enrollment request is invalid")
		return
	}
	name, err := sanitizeEnrollmentName(request.Name)
	if err != nil {
		s.logger.Info("relay: enrollment request invalid", "outcome", "invalid")
		s.writeError(w, r, http.StatusBadRequest, relayproto.CodeEnrollInvalid, "the enrollment request is invalid")
		return
	}

	s.enrollMu.Lock()
	defer s.enrollMu.Unlock()

	s.mu.Lock()
	existing := s.enrolled[request.RelayID]
	dynamicCount := len(s.dynamicEnrolled)
	s.mu.Unlock()
	if existing != nil {
		if constantTimeEqualsHash(existing.tokenHash, tokenHash) {
			s.logger.Info("relay: enrollment replay", "relay_id", request.RelayID, "outcome", "existing")
			writeEnrollResponse(w, request.RelayID, false)
			return
		}
		s.logger.Info("relay: enrollment conflict", "relay_id", request.RelayID, "outcome", "conflict")
		s.writeError(w, r, http.StatusConflict, relayproto.CodeEnrollConflict,
			"server identity is already enrolled")
		return
	}
	maxServers := s.enrollMax
	if maxServers <= 0 {
		maxServers = defaultEnrollmentMaxServers
	}
	if dynamicCount >= maxServers {
		s.logger.Info("relay: enrollment capacity reached", "relay_id", request.RelayID, "outcome", "capacity")
		s.writeError(w, r, http.StatusServiceUnavailable, relayproto.CodeCapacity,
			"the relay's enrollment capacity is full")
		return
	}

	records := make([]enrolledRecord, 0, dynamicCount+1)
	s.mu.Lock()
	for relayID := range s.dynamicEnrolled {
		if entry := s.enrolled[relayID]; entry != nil {
			records = append(records, enrolledRecord{
				relayID: relayID, name: entry.name, tokenHash: entry.tokenHash,
			})
		}
	}
	s.mu.Unlock()
	records = append(records, enrolledRecord{relayID: request.RelayID, name: name, tokenHash: tokenHash})
	if err := persistEnrollmentStore(s.cfg.Enrollment.StoreFile, records); err != nil {
		s.logger.Error("relay: enrollment persist failed", "relay_id", request.RelayID,
			"outcome", "persist_failed", "error", err)
		s.writeError(w, r, http.StatusInternalServerError, "relay_internal_error",
			"the enrollment could not be persisted")
		return
	}
	s.mu.Lock()
	s.enrolled[request.RelayID] = &enrolledServer{
		relayID: request.RelayID, name: name, tokenHash: tokenHash,
	}
	s.dynamicEnrolled[request.RelayID] = true
	s.mu.Unlock()

	s.logger.Info("relay: server enrolled", "relay_id", request.RelayID, "outcome", "created")
	writeEnrollResponse(w, request.RelayID, true)
}

// decodeEnrollRequest decodes exactly one strict EnrollRequest object within
// the 16 KiB body cap.
func decodeEnrollRequest(w http.ResponseWriter, r *http.Request) (relayproto.EnrollRequest, error) {
	var request relayproto.EnrollRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, enrollMaxBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return request, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return request, fmt.Errorf("trailing data after JSON object")
	}
	return request, nil
}

// writeEnrollResponse renders the JSON enrollment reply.
func writeEnrollResponse(w http.ResponseWriter, relayID string, created bool) {
	body, _ := json.Marshal(relayproto.EnrollResponse{RelayID: relayID, Created: created})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
