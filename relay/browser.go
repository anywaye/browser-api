package main

import (
	"encoding/json"
	"net/http"
)

// Protocol version and capability list. Clients call /version before using a
// relay so they can degrade gracefully when an older extension is connected.
const protocolVersion = 1

var protocolCapabilities = []string{
	"fetch", "handoff", "tabs", "eval",
	"navigate", "wait_for", "snapshot", "input",
}

func clientParam(v any) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return "default"
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ext := s.ext
	s.mu.Unlock()
	info := map[string]any{
		"version":      version,
		"protocol":     protocolVersion,
		"capabilities": protocolCapabilities,
		"connected":    ext != nil,
	}
	if ext != nil {
		info["browser"] = ext.browser
		info["extension_protocol"] = ext.protocol
		info["extension_capabilities"] = ext.capabilities
	}
	writeJSON(w, info)
}

// handleNavigate loads a URL in a held tab and waits for the load event.
func (s *Server) handleNavigate(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST only", 405)
		return
	}
	var req struct {
		Client    string `json:"client"`
		TabID     any    `json:"tab_id"`
		URL       string `json:"url"`
		WaitUntil string `json:"wait_until"`
		Timeout   int    `json:"timeout_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "bad request: " + err.Error()})
		return
	}
	if req.URL == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "url required"})
		return
	}
	if req.WaitUntil == "" {
		req.WaitUntil = "load"
	}
	res, err := s.sendCommand("navigate", map[string]any{
		"client": req.Client, "tab_id": req.TabID,
		"url": req.URL, "wait_until": req.WaitUntil, "timeout_ms": req.Timeout,
	}, req.Timeout)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": res.OK, "result": res.Value, "error": res.Error})
}

// handleWaitFor waits for a selector, text or load state in a held tab.
func (s *Server) handleWaitFor(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST only", 405)
		return
	}
	var req struct {
		Client   string `json:"client"`
		TabID    any    `json:"tab_id"`
		Selector string `json:"selector"`
		Text     string `json:"text"`
		Timeout  int    `json:"timeout_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "bad request: " + err.Error()})
		return
	}
	res, err := s.sendCommand("wait_for", map[string]any{
		"client": req.Client, "tab_id": req.TabID,
		"selector": req.Selector, "text": req.Text, "timeout_ms": req.Timeout,
	}, req.Timeout)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": res.OK, "result": res.Value, "error": res.Error})
}

// handleSnapshot returns a bounded DOM outline with stable element refs.
func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST only", 405)
		return
	}
	var req struct {
		Client  string `json:"client"`
		TabID   any    `json:"tab_id"`
		Timeout int    `json:"timeout_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "bad request: " + err.Error()})
		return
	}
	res, err := s.sendCommand("snapshot", map[string]any{
		"client": req.Client, "tab_id": req.TabID,
	}, req.Timeout)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": res.OK, "snapshot": res.Value, "error": res.Error})
}

// handleInput performs one action on a ref from a snapshot.
func (s *Server) handleInput(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST only", 405)
		return
	}
	var req struct {
		Client  string `json:"client"`
		TabID   any    `json:"tab_id"`
		Action  string `json:"action"`
		Ref     string `json:"ref"`
		Value   string `json:"value"`
		Timeout int    `json:"timeout_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "bad request: " + err.Error()})
		return
	}
	if req.Action == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "action required"})
		return
	}
	res, err := s.sendCommand("input", map[string]any{
		"client": req.Client, "tab_id": req.TabID,
		"action": req.Action, "ref": req.Ref, "value": req.Value,
	}, req.Timeout)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": res.OK, "result": res.Value, "error": res.Error})
}
