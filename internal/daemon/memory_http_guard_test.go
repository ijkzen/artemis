package daemon_test

import (
	"net/http"
	"strings"
	"testing"
)

// Invariant: over real HTTP, memoryEnabled cannot be patched into config (HTTP
// 400 config_forbidden) and no viewer HTTP endpoints exist on the daemon.
func TestMemoryHTTPConfigPatchForbiddenAndNoViewerRoutes(t *testing.T) {
	t.Parallel()
	ts, _, _, _ := configTestServer(t)

	status, body := configRequest(t, http.MethodPatch, ts.URL+"/api/v1/config", `{"memoryEnabled":false}`)
	if status != http.StatusBadRequest || !strings.Contains(string(body), "config_forbidden") {
		t.Fatalf("PATCH memoryEnabled status=%d body=%s, want 400 config_forbidden", status, body)
	}
	status, body = configRequest(t, http.MethodPatch, ts.URL+"/api/v1/config", `{"memory":false}`)
	if status != http.StatusBadRequest {
		t.Fatalf("PATCH memory status=%d body=%s, want 400", status, body)
	}
	for _, path := range []string{"/api/v1/memory", "/api/v1/memory/catalog", "/api/v1/memory/files"} {
		status, body = configRequest(t, http.MethodGet, ts.URL+path, "")
		if status != http.StatusNotFound {
			t.Fatalf("GET %s status=%d body=%s, want 404 (no viewer API)", path, status, body)
		}
	}
}
