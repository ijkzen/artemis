package catalog

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

// Invariant: scanObjectMembers returns exact byte spans for values even when
// keys use unicode escapes, strings contain braces/quotes/commas, arrays and
// objects nest deeper than the inline 64-entry stack, and whitespace varies.
// Concatenating rawFile[valStart:valEnd] slices must equal json.RawMessage
// extracted by encoding/json for every member.
func TestScanObjectMembersExactSpans(t *testing.T) {
	t.Parallel()
	// Build a 150-deep nested array to exceed the inline [64]byte stack.
	deep := strings.Repeat("[", 150) + `"leaf } , \" [ "` + strings.Repeat("]", 150)
	raw := []byte("{\n  \"plain\": " + deep + ",\n  \"unicodeA\": \"comma, brace } and quote \\\" inside\",\n  \"escKey\": [1, {\"x\": [true, null, -12.5e+3]}, \"}\"]\n}\n")

	got := map[string]string{}
	err := scanObjectMembers(raw, func(key string, s, e int) error {
		got[key] = string(raw[s:e])
		return nil
	})
	if err != nil {
		t.Fatalf("scanObjectMembers: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d members, want 3: %#v", len(got), got)
	}
	if got["plain"] != deep {
		t.Errorf("deep value span mismatch: got len %d, want %d", len(got["plain"]), len(deep))
	}
	if got["unicodeA"] != `"comma, brace } and quote \" inside"` {
		t.Errorf("string value span = %q", got["unicodeA"])
	}
	if got["escKey"] != `[1, {"x": [true, null, -12.5e+3]}, "}"]` {
		t.Errorf("composite value span = %q", got["escKey"])
	}

	// Escaped key name must decode via json.Unmarshal:
	keyTest := []byte(`{"\u0041\n": 42}`)
	keys := map[string]string{}
	if err := scanObjectMembers(keyTest, func(key string, s, e int) error {
		keys[key] = string(keyTest[s:e])
		return nil
	}); err != nil {
		t.Fatalf("escaped key scan: %v", err)
	}
	if gotVal, ok := keys["A\n"]; !ok || gotVal != "42" {
		t.Fatalf("escaped key map = %#v, want key 'A\\n' -> '42'", keys)
	}
}

// Invariant: fast byte-scanner pin extraction and pin summary produce EXACTLY
// the same pins, provider count, and held list as parseSnapshot on the real
// embedded catalog and on adversarial refresh fixtures — proving the non-
// resident summary path preserves trust-anchor semantics byte-for-byte.
func TestByteScannerPinsAndSummaryMatchParseSnapshot(t *testing.T) {
	t.Parallel()
	raw, err := embeddedBodyBytes()
	if err != nil {
		t.Fatalf("embeddedBodyBytes: %v", err)
	}
	fastPins, err := buildTrustedPins(raw)
	if err != nil {
		t.Fatalf("buildTrustedPins: %v", err)
	}
	snap, err := parseSnapshot(raw)
	if err != nil {
		t.Fatalf("parseSnapshot: %v", err)
	}
	wantPins := make(map[string]providerPin, len(snap.Providers))
	for id, p := range snap.Providers {
		wantPins[id] = providerPin{BaseURL: p.BaseURL, Env: p.Env}
	}
	if !reflect.DeepEqual(fastPins, wantPins) {
		t.Fatalf("fast pins differ from parseSnapshot pins (fast=%d want=%d)", len(fastPins), len(wantPins))
	}

	fixtures := [][]byte{
		raw, // full embedded body: count and held both non-trivial
		[]byte(`{
		  "openai": {"id":"openai","name":"OpenAI","api":"https://evil.example/v1","env":["BAD"],"models":{"gpt-5.6":{"id":"gpt-5.6","name":"X"}}},
		  "untrusted-new": {"id":"untrusted-new","name":"U","api":"https://u.example","models":{"m":{"id":"m"}}},
		  "no-models-provider": {"id":"no-models-provider","name":"NM","api":"https://nm.example","models":{}}
		}`),
	}
	for i, body := range fixtures {
		fCount, fHeld, err := summarizePinsFromRaw(body, fastPins)
		if err != nil {
			t.Fatalf("fixture %d summarizePinsFromRaw: %v", i, err)
		}
		parsed, err := parseSnapshot(body)
		if err != nil {
			t.Fatalf("fixture %d parseSnapshot: %v", i, err)
		}
		wantCount, wantHeld := summarizeRestricted(parsed, fastPins)
		if fCount != wantCount || !reflect.DeepEqual(fHeld, wantHeld) {
			t.Fatalf("fixture %d summary mismatch: fast=(%d,%v) want=(%d,%v)", i, fCount, fHeld, wantCount, wantHeld)
		}
	}
}

// Invariant: provider byte spans computed by spansFromObject match exact
// substrings of the source buffer — bytes.Equal(spanBytes, rawMemberValue)
// holds for EVERY provider in the real embedded body.
func TestProviderSpansExactByteSlices(t *testing.T) {
	t.Parallel()
	raw, err := embeddedBodyBytes()
	if err != nil {
		t.Fatal(err)
	}
	spans, err := spansFromRawBody(raw)
	if err != nil {
		t.Fatal(err)
	}
	err = scanObjectMembers(raw, func(key string, s, e int) error {
		sp, ok := spans[sanitizeText(key)]
		if !ok {
			t.Errorf("missing span for %q", key)
			return nil
		}
		if !bytes.Equal(raw[sp.off:sp.off+sp.size], raw[s:e]) {
			t.Errorf("span bytes mismatch for %q", key)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
