package secret_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/secret"
)

// canary is a planted credential. Every test asserts it never crosses a
// formatting or serialization boundary.
const canary = "sk-canary-0123456789abcdef"

// redacted is the literal the public contract promises. It is written here,
// not imported, so the test fails if the package changes its mind.
const redacted = "[REDACTED]"

func TestSecretValueRevealsOnlyOnDemand(t *testing.T) {
	t.Parallel()

	s := secret.New(canary)
	if got := s.Value(); got != canary {
		t.Errorf("Value() = %q, want the secret", got)
	}
}

func TestSecretRedactsEveryFormatVerb(t *testing.T) {
	t.Parallel()

	s := secret.New(canary)
	pointer := &s
	for _, format := range []string{"%v", "%s", "%q", "%x", "%X", "%d", "%+v", "%#v"} {
		format := format
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			got := fmt.Sprintf(format, s)
			if strings.Contains(got, canary) {
				t.Fatalf("Sprintf(%q) leaked the secret: %s", format, got)
			}
			if got != redacted {
				t.Errorf("Sprintf(%q) = %q, want %q", format, got, redacted)
			}
			if got := fmt.Sprintf(format, pointer); strings.Contains(got, canary) {
				t.Fatalf("Sprintf(%q, *Secret) leaked the secret: %s", format, got)
			}
		})
	}
}

func TestSecretRedactsInsideStructs(t *testing.T) {
	t.Parallel()

	type holder struct {
		Name       string
		Credential secret.Secret
	}
	value := holder{Name: "openai", Credential: secret.New(canary)}
	for _, format := range []string{"%v", "%+v", "%#v"} {
		got := fmt.Sprintf(format, value)
		if strings.Contains(got, canary) {
			t.Fatalf("Sprintf(%q, struct) leaked the secret: %s", format, got)
		}
		if !strings.Contains(got, "openai") {
			t.Errorf("Sprintf(%q, struct) = %q, want the non-secret field", format, got)
		}
	}
}

func TestSecretRedactsJSON(t *testing.T) {
	t.Parallel()

	t.Run("value", func(t *testing.T) {
		t.Parallel()
		raw, err := json.Marshal(secret.New(canary))
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if got, want := string(raw), `"`+redacted+`"`; got != want {
			t.Errorf("JSON = %s, want %s", got, want)
		}
	})
	t.Run("struct", func(t *testing.T) {
		t.Parallel()
		value := struct {
			Name       string        `json:"name"`
			Credential secret.Secret `json:"credential"`
		}{Name: "openai", Credential: secret.New(canary)}
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if strings.Contains(string(raw), canary) {
			t.Fatalf("JSON leaked the secret: %s", raw)
		}
		if got, want := string(raw), `{"name":"openai","credential":"`+redacted+`"}`; got != want {
			t.Errorf("JSON = %s, want %s", got, want)
		}
	})
	t.Run("map", func(t *testing.T) {
		t.Parallel()
		raw, err := json.Marshal(map[string]secret.Secret{"credential": secret.New(canary)})
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if strings.Contains(string(raw), canary) {
			t.Fatalf("JSON map leaked the secret: %s", raw)
		}
	})
}

func TestSecretRedactsTextEncoding(t *testing.T) {
	t.Parallel()

	raw, err := secret.New(canary).MarshalText()
	if err != nil {
		t.Fatalf("MarshalText: %v", err)
	}
	if got, want := string(raw), redacted; got != want {
		t.Errorf("MarshalText = %q, want %q", got, want)
	}
}

func TestSecretRedactsStructuredLogs(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	s := secret.New(canary)
	logger.Info("request", "credential", s)
	logger.Info("request", slog.Any("credential", s))
	if strings.Contains(buf.String(), canary) {
		t.Fatalf("slog leaked the secret: %s", buf.String())
	}
}

func TestSecretRedactsThroughErrorWrapping(t *testing.T) {
	t.Parallel()

	type authError struct {
		Credential secret.Secret
	}

	base := fmt.Errorf("provider %q rejected the request: %w",
		"openai", fmt.Errorf("auth failed: %v", secret.New(canary)))
	assertNoSecret(t, base.Error())

	wrapped := fmt.Errorf("stream: %w", fmt.Errorf("connect: %w", base))
	assertNoSecret(t, wrapped.Error())

	// A struct holding a Secret still redacts when formatted as an error.
	holder := fmt.Errorf("wrap: %w", fmt.Errorf("%v", authError{Credential: secret.New(canary)}))
	assertNoSecret(t, holder.Error())
	if !strings.Contains(holder.Error(), "auth failed") && !strings.Contains(holder.Error(), "wrap:") {
		t.Errorf("wrapped error lost its message: %s", holder.Error())
	}
}

func TestSecretRedactsAsAnErrorField(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf("connect: %w", errWithSecret{Secret: secret.New(canary)})
	assertNoSecret(t, err.Error())

	var target errWithSecret
	if !errors.As(err, &target) {
		t.Fatal("errors.As did not find the wrapped error")
	}
	assertNoSecret(t, fmt.Sprintf("%+v", target))
}

type errWithSecret struct {
	Secret secret.Secret
}

func (e errWithSecret) Error() string { return "provider rejected credentials" }

func assertNoSecret(t *testing.T, text string) {
	t.Helper()
	if strings.Contains(text, canary) {
		t.Fatalf("secret leaked: %s", text)
	}
}
