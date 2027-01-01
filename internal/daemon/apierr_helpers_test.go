package daemon_test

import (
	"errors"
	"testing"

	"github.com/ijkzen/artemis/internal/apierr"
)

func wantAPICode(t *testing.T, err error, status int, code string) {
	t.Helper()
	var api *apierr.Error
	if !errors.As(err, &api) {
		t.Fatalf("error = %v, want an *apierr.Error", err)
	}
	if api.Status != status || api.Code != code {
		t.Errorf("API error = %d %q, want %d %q", api.Status, api.Code, status, code)
	}
}
