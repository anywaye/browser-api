package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return port
}

func startRelay(t *testing.T, port int) *Server {
	t.Helper()
	s := NewServer(port, t.TempDir())
	go func() { _ = s.Run() }()
	for i := 0; i < 50; i++ {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
		if err == nil {
			resp.Body.Close()
			return s
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("relay did not start")
	return nil
}

func fakeExtension(t *testing.T, port int, browser, token string) {
	t.Helper()
	header := http.Header{"Origin": []string{"chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}
	conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws", port), header)
	if err != nil {
		t.Fatal(err)
	}
	var challenge WSMessage
	if err := conn.ReadJSON(&challenge); err != nil {
		t.Fatal(err)
	}
	proof := hmacProof(token, challenge.Nonce+"|"+fmt.Sprintf("127.0.0.1:%d/extension", port))
	if err := conn.WriteJSON(WSMessage{Type: "hello", Browser: browser, Proof: proof,
		Protocol: protocolVersion, Capabilities: protocolCapabilities}); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			var msg WSMessage
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			if msg.Type != "command" {
				continue
			}
			result := CommandResult{OK: true}
			switch msg.Action {
			case "fetch":
				result.HTML = "<html><body><h1>Conformance</h1></body></html>"
				result.FinalURL = "https://example.com"
				if raw, _ := msg.Params["url"].(string); strings.Contains(raw, "rate") {
					result.Status = 429
				}
			case "tabs":
				client, _ := msg.Params["client"].(string)
				if msg.Params["action"] == "open" {
					result.Tabs = []map[string]any{{"tab_id": client + ":1", "url": "https://example.com"}}
				}
			case "eval":
				result.Value = "conformance"
			case "input":
				if ref, _ := msg.Params["ref"].(string); ref == "challenge" {
					result.Value = map[string]any{"challenge": true, "action": "click"}
				} else {
					result.Value = map[string]any{"action": "click", "navigated": false}
				}
			case "snapshot":
				result.Value = map[string]any{"generation": "1", "entries": []any{map[string]any{
					"ref": "e0", "role": "button", "name": "OK", "depth": 1,
				}}}
			case "screenshot":
				result.Value = map[string]any{"data": "aGVsbG8=", "format": "png"}
			case "console", "network":
				result.Value = []any{map[string]any{"method": "Runtime.consoleAPICalled"}}
			}
			_ = conn.WriteJSON(WSMessage{Type: "result", ID: msg.ID, Result: &result})
		}
	}()
}

func post(t *testing.T, port int, path string, body any) map[string]any {
	t.Helper()
	data, _ := json.Marshal(body)
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d%s", port, path), "application/json", strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func waitConnected(t *testing.T, port int) {
	t.Helper()
	for i := 0; i < 100; i++ {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/status", port))
		if err == nil {
			var out map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&out)
			resp.Body.Close()
			if out["connected"] == true {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("extension did not connect")
}

func TestConformanceHandshakeAndCommands(t *testing.T) {
	port := freePort(t)
	s := startRelay(t, port)
	if err := saveTokenFor(s.configDir, "Chrome", "conf-token"); err != nil {
		t.Fatal(err)
	}
	fakeExtension(t, port, "Chrome", "conf-token")
	waitConnected(t, port)

	cases := []struct {
		path string
		body any
	}{
		{"/fetch", map[string]any{"url": "https://example.com"}},
		{"/tabs", map[string]any{"action": "open", "client": "a", "url": "https://example.com"}},
		{"/tabs", map[string]any{"action": "list", "client": "a"}},
		{"/eval", map[string]any{"tab_id": "a:1", "expression": "1+1"}},
		{"/navigate", map[string]any{"tab_id": "a:1", "url": "https://example.com"}},
		{"/wait_for", map[string]any{"tab_id": "a:1", "selector": "h1"}},
		{"/snapshot", map[string]any{"tab_id": "a:1", "interactive": true}},
		{"/input", map[string]any{"tab_id": "a:1", "action": "click", "ref": "e0", "generation": "1"}},
		{"/screenshot", map[string]any{"tab_id": "a:1", "selector": "h1"}},
		{"/console", map[string]any{"tab_id": "a:1", "action": "read"}},
		{"/network", map[string]any{"tab_id": "a:1", "action": "read"}},
		{"/tabs", map[string]any{"action": "close", "client": "a", "tab_id": "a:1"}},
	}
	for _, tc := range cases {
		out := post(t, port, tc.path, tc.body)
		if out["ok"] != true {
			t.Errorf("%s %v failed: %v", tc.path, tc.body, out["error"])
		}
	}
	resp, _ := http.Get(fmt.Sprintf("http://127.0.0.1:%d/version", port))
	var version map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&version)
	resp.Body.Close()
	if version["protocol"] != float64(protocolVersion) {
		t.Fatalf("version = %v", version)
	}
}

func TestConformancePairingExpiry(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "pairing_code"), []byte("123456"), 0600)
	_ = os.WriteFile(pairingCodeStamp(dir), []byte("1"), 0600)
	if pairingCodeFresh(dir) {
		t.Fatal("old pairing code should be expired")
	}
	stampPairingCode(dir)
	if !pairingCodeFresh(dir) {
		t.Fatal("fresh pairing code should be valid")
	}
}

func TestConformanceRejectsBadProof(t *testing.T) {
	port := freePort(t)
	s := startRelay(t, port)
	_ = saveTokenFor(s.configDir, "Chrome", "right-token")
	header := http.Header{"Origin": []string{"chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}
	conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws", port), header)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var challenge WSMessage
	_ = conn.ReadJSON(&challenge)
	_ = conn.WriteJSON(WSMessage{Type: "hello", Browser: "Chrome", Proof: "wrong"})
	var reply WSMessage
	_ = conn.ReadJSON(&reply)
	if reply.Type != "error" || !strings.Contains(reply.Error, "pairing") {
		t.Fatalf("expected pairing error, got %+v", reply)
	}
}

func TestConformanceSecurityValidation(t *testing.T) {
	if validateExtensionOrigin("https://example.com") {
		t.Fatal("web origin accepted")
	}
	if !validateExtensionOrigin("chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa") {
		t.Fatal("extension origin rejected")
	}
	r, _ := http.NewRequest("POST", "http://127.0.0.1:19999/fetch", strings.NewReader("{}"))
	r.Host = "evil.example"
	if err := validateHTTPRequest(r); err == nil {
		t.Fatal("evil Host accepted")
	}
	r.Host = "127.0.0.1:19999"
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if err := validateHTTPRequest(r); err == nil {
		t.Fatal("cross-site request accepted")
	}
}

func TestConformanceErrorCodesAndDoctor(t *testing.T) {
	port := freePort(t)
	_ = startRelay(t, port)
	out := post(t, port, "/eval", map[string]any{"expression": "1"})
	errObj, ok := out["error"].(map[string]any)
	if !ok {
		t.Fatalf("expected structured error, got %v", out["error"])
	}
	if errObj["code"] != "NEED_SETUP" && errObj["code"] != "NOT_CONNECTED" {
		t.Fatalf("unexpected code %v", errObj["code"])
	}
	doctor := post(t, port, "/doctor", map[string]any{})
	if doctor["ok"] != true {
		t.Fatalf("doctor failed: %v", doctor)
	}
	checks, ok := doctor["checks"].(map[string]any)
	if !ok || checks["protocol"] == nil || checks["limits"] == nil {
		t.Fatalf("doctor checks incomplete: %v", doctor)
	}
}

func TestConformanceLimitKeyAndErrorMapping(t *testing.T) {
	if got := limitKey(map[string]any{"url": "https://example.com/a"}); got != "example.com" {
		t.Fatalf("limitKey = %q", got)
	}
	if got := limitKey(map[string]any{"client": "reach"}); got != "client:reach" {
		t.Fatalf("limitKey = %q", got)
	}
	for message, code := range map[string]string{
		"STALE_REF: page changed": "STALE_REF",
		"READ_ONLY: tab refuses":  "READ_ONLY",
		"browser queue full":      "BUSY",
		"timeout waiting":         "TIMEOUT",
		"Not logged into x.com":   "NEED_LOGIN",
	} {
		if got := errorInfo(message)["code"]; got != code {
			t.Errorf("errorInfo(%q) = %v, want %s", message, got, code)
		}
	}
}
func TestConformanceChallengeAndRateLimitSignals(t *testing.T) {
	port := freePort(t)
	s := startRelay(t, port)
	_ = saveTokenFor(s.configDir, "Chrome", "signal-token")
	fakeExtension(t, port, "Chrome", "signal-token")
	waitConnected(t, port)

	rate := post(t, port, "/fetch", map[string]any{"url": "https://example.com/rate"})
	if rate["rate_limited"] != true {
		t.Fatalf("rate limit not signalled: %v", rate)
	}
	if signal, ok := rate["error_signal"].(map[string]any); !ok || signal["code"] != "RATE_LIMITED" {
		t.Fatalf("bad rate-limit signal: %v", rate["error_signal"])
	}
	challenge := post(t, port, "/input", map[string]any{"tab_id": "a:1", "action": "click", "ref": "challenge"})
	if challenge["challenge"] != true {
		t.Fatalf("challenge not signalled: %v", challenge)
	}
	if signal, ok := challenge["error_signal"].(map[string]any); !ok || signal["code"] != "PLATFORM_BLOCKED" {
		t.Fatalf("bad challenge signal: %v", challenge["error_signal"])
	}
}
