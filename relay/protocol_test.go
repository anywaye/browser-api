package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientParam(t *testing.T) {
	if got := clientParam("reach"); got != "reach" {
		t.Fatalf("clientParam = %q, want reach", got)
	}
	if got := clientParam(nil); got != "default" {
		t.Fatalf("clientParam(nil) = %q, want default", got)
	}
}

func TestVersionEndpoint(t *testing.T) {
	s := NewServer(19999, t.TempDir())
	rec := httptest.NewRecorder()
	s.handleVersion(rec, httptest.NewRequest("GET", "/version", nil))
	var info map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if info["protocol"] != float64(protocolVersion) {
		t.Fatalf("protocol = %v, want %d", info["protocol"], protocolVersion)
	}
	caps, ok := info["capabilities"].([]any)
	if !ok || len(caps) != len(protocolCapabilities) {
		t.Fatalf("capabilities = %v", info["capabilities"])
	}
	if info["connected"] != false {
		t.Fatalf("connected = %v, want false", info["connected"])
	}
}

func TestPrimitivesRequireExtension(t *testing.T) {
	s := NewServer(19999, t.TempDir())
	for _, tc := range []struct {
		name    string
		handler func(w *httptest.ResponseRecorder, body string)
	}{
		{"navigate", func(w *httptest.ResponseRecorder, body string) {
			s.handleNavigate(w, httptest.NewRequest("POST", "/navigate", strings.NewReader(body)))
		}},
		{"eval", func(w *httptest.ResponseRecorder, body string) {
			s.handleEval(w, httptest.NewRequest("POST", "/eval", strings.NewReader(body)))
		}},
	} {
		w := httptest.NewRecorder()
		tc.handler(w, `{"tab_id":"x","expression":"1","url":"https://example.com"}`)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out["ok"] != false {
			t.Errorf("%s succeeded without extension: %v", tc.name, out)
		}
	}
}
