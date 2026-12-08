package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestFetchBridge(t *testing.T) {
	// Start server
	srv := NewServer(20099, t.TempDir())
	go srv.Run()
	time.Sleep(500 * time.Millisecond)

	// Connect as extension
	wsURL := "ws://127.0.0.1:20099/ws"
	header := http.Header{"Origin": []string{"chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if err := os.WriteFile(tokenPath(srv.configDir), []byte("test-token"), 0600); err != nil {
		t.Fatal(err)
	}
	// hello now requires a paired token
	conn.WriteJSON(WSMessage{Type: "hello", Browser: "Chrome", Token: "test-token"})

	// listen for commands
	go func() {
		for {
			var msg WSMessage
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			if msg.Type == "command" {
				res := CommandResult{OK: true, HTML: "<html><body><h1>Test</h1></body></html>", FinalURL: "https://example.com", Status: 200}
				conn.WriteJSON(WSMessage{Type: "result", ID: msg.ID, Result: &res})
			}
		}
	}()

	time.Sleep(200 * time.Millisecond)

	// call /fetch
	resp, err := http.Post("http://127.0.0.1:20099/fetch", "application/json",
		strings.NewReader(`{"url":"https://example.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var result map[string]any
	json.NewDecoder(resp.Body).Decode(&result)
	fmt.Printf("result: ok=%v, html=%v\n", result["ok"], result["html"])
	if result["ok"] != true {
		t.Fatalf("expected ok=true, got %v (error: %v)", result["ok"], result["error"])
	}
	if !strings.Contains(result["html"].(string), "Test") {
		t.Fatalf("html missing expected content")
	}
}
