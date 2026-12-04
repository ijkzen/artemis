package apierr_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/apierr"
)

func TestWriteRendersTheErrorEnvelope(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	apierr.Write(rec, apierr.New(http.StatusConflict, apierr.TypeConflict,
		"workspace_exists", "a workspace is already registered for this root"))

	if rec.Code != http.StatusConflict {
		t.Errorf("status = %d, want 409", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	// Exactly the documented envelope, with nothing added.
	want := `{"error":{"type":"conflict","code":"workspace_exists","message":"a workspace is already registered for this root","status":409}}`
	if got := rec.Body.String(); strings.TrimSpace(got) != want {
		t.Errorf("body = %s, want %s", got, want)
	}
}

func TestStatusCodeCarriesTheEnvelopeForGeneratedHandlers(t *testing.T) {
	t.Parallel()

	err := apierr.New(http.StatusNotFound, apierr.TypeNotFound, "session_not_found", "session not found")
	var typed *apierr.Error
	if !errors.As(error(err), &typed) || typed != err {
		t.Fatal("New does not produce a *Error matchable with errors.As")
	}

	status := err.StatusCode()
	if status.StatusCode != http.StatusNotFound {
		t.Errorf("StatusCode = %d, want 404", status.StatusCode)
	}
	body := status.Response.Error
	if body.Type != apierr.TypeNotFound || body.Code != "session_not_found" ||
		body.Message != "session not found" || body.Status.Value != http.StatusNotFound {
		t.Errorf("envelope = %+v, want the not_found/session_not_found body with status 404", body)
	}
}

func TestWriteHidesInternalDetails(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	apierr.Write(rec, errors.New("open /Users/me/.artemis/artemisd.db: permission denied"))

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	want := `{"error":{"type":"internal","code":"internal_error","message":"internal server error","status":500}}`
	if got := rec.Body.String(); strings.TrimSpace(got) != want {
		t.Errorf("body = %s, want the generic envelope %s", got, want)
	}
}
