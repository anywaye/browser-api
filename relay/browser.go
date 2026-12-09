package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
)

// Protocol version and capability list. Clients call /version before using a
// relay so they can degrade gracefully when an older extension is connected.
const protocolVersion = 1

var protocolCapabilities = []string{
	"fetch", "handoff", "tabs", "eval",
	"navigate", "wait_for", "snapshot", "input",
	"screenshot", "console", "network",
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
		Browser   string `json:"browser"`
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
		"client": req.Client, "browser": req.Browser, "tab_id": req.TabID,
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
		Browser  string `json:"browser"`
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
		"client": req.Client, "browser": req.Browser, "tab_id": req.TabID,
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
		Client      string `json:"client"`
		Browser     string `json:"browser"`
		TabID       any    `json:"tab_id"`
		Within      string `json:"within"`
		Find        string `json:"find"`
		Depth       int    `json:"depth"`
		Context     int    `json:"context"`
		Limit       int    `json:"limit"`
		Interactive bool   `json:"interactive"`
		Timeout     int    `json:"timeout_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "bad request: " + err.Error()})
		return
	}
	res, err := s.sendCommand("snapshot", map[string]any{
		"client": req.Client, "browser": req.Browser, "tab_id": req.TabID,
		"within": req.Within, "find": req.Find, "depth": req.Depth,
		"context": req.Context, "limit": req.Limit, "interactive": req.Interactive,
	}, req.Timeout)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if res.OK {
		if snapshot, ok := res.Value.(map[string]any); ok {
			key := clientParam(req.Client) + ":" + fmt.Sprint(req.TabID)
			entries := snapshotEntries(snapshot["entries"])
			snapshotPrev.Lock()
			previous := snapshotPrev.m[key]
			added, removed := diffEntries(previous, entries)
			snapshotPrev.m[key] = entries
			snapshotPrev.Unlock()
			snapshot["diff"] = map[string]any{"added": added, "removed": removed}
			snapshot["delta"] = len(added) > 0 || len(removed) > 0
		}
	}
	writeJSON(w, map[string]any{"ok": res.OK, "snapshot": res.Value, "error": res.Error})
}

var snapshotPrev = struct {
	sync.Mutex
	m map[string][]map[string]any
}{m: map[string][]map[string]any{}}

func snapshotEntries(value any) []map[string]any {
	items, _ := value.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if entry, ok := item.(map[string]any); ok {
			out = append(out, entry)
		}
	}
	return out
}

func diffEntries(previous, current []map[string]any) ([]map[string]any, []map[string]any) {
	old := map[string]map[string]any{}
	for _, e := range previous {
		old[fmt.Sprint(e["ref"])] = e
	}
	newSet := map[string]map[string]any{}
	for _, e := range current {
		newSet[fmt.Sprint(e["ref"])] = e
	}
	var added, removed []map[string]any
	for ref, e := range newSet {
		if _, ok := old[ref]; !ok {
			added = append(added, e)
		}
	}
	for ref, e := range old {
		if _, ok := newSet[ref]; !ok {
			removed = append(removed, e)
		}
	}
	return added, removed
}

// handleInput performs one action on a ref from a snapshot.
func (s *Server) handleInput(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST only", 405)
		return
	}
	var req struct {
		Client     string `json:"client"`
		Browser    string `json:"browser"`
		TabID      any    `json:"tab_id"`
		Action     string `json:"action"`
		Ref        string `json:"ref"`
		Value      string `json:"value"`
		Generation string `json:"generation"`
		Timeout    int    `json:"timeout_ms"`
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
		"client": req.Client, "browser": req.Browser, "tab_id": req.TabID,
		"action": req.Action, "ref": req.Ref, "value": req.Value,
		"generation": req.Generation,
	}, req.Timeout)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	out := map[string]any{"ok": res.OK, "result": res.Value, "error": res.Error}
	if value, ok := res.Value.(map[string]any); ok && value["challenge"] == true {
		out["challenge"] = true
		out["error_signal"] = errorInfo("platform blocked: verification challenge")
	}
	writeJSON(w, out)
}

// handleScreenshot captures a PNG/JPEG of a held tab via CDP.
func (s *Server) handleScreenshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST only", 405)
		return
	}
	var req struct {
		Client   string `json:"client"`
		Browser  string `json:"browser"`
		TabID    any    `json:"tab_id"`
		Format   string `json:"format"`
		Quality  int    `json:"quality"`
		FullPage bool   `json:"full_page"`
		Selector string `json:"selector"`
		PDF      bool   `json:"pdf"`
		Timeout  int    `json:"timeout_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "bad request: " + err.Error()})
		return
	}
	if req.Format == "" {
		req.Format = "png"
	}
	res, err := s.sendCommand("screenshot", map[string]any{
		"client": clientParam(req.Client), "browser": req.Browser, "tab_id": req.TabID,
		"format": req.Format, "quality": req.Quality, "full_page": req.FullPage,
		"selector": req.Selector, "pdf": req.PDF,
	}, req.Timeout)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": res.OK, "image": res.Value, "error": res.Error})
}

// handleConsole starts/stops/reads console events for a held tab.
func (s *Server) handleConsole(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST only", 405)
		return
	}
	var req struct {
		Client  string `json:"client"`
		Browser string `json:"browser"`
		TabID   any    `json:"tab_id"`
		Action  string `json:"action"`
		Timeout int    `json:"timeout_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "bad request: " + err.Error()})
		return
	}
	res, err := s.sendCommand("console", map[string]any{
		"client": clientParam(req.Client), "browser": req.Browser, "tab_id": req.TabID, "action": req.Action,
	}, req.Timeout)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": res.OK, "events": res.Value, "error": res.Error})
}

// handleNetwork starts/stops/reads network events for a held tab.
func (s *Server) handleNetwork(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST only", 405)
		return
	}
	var req struct {
		Client  string `json:"client"`
		Browser string `json:"browser"`
		TabID   any    `json:"tab_id"`
		Action  string `json:"action"`
		Timeout int    `json:"timeout_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "bad request: " + err.Error()})
		return
	}
	res, err := s.sendCommand("network", map[string]any{
		"client": clientParam(req.Client), "browser": req.Browser, "tab_id": req.TabID, "action": req.Action,
	}, req.Timeout)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": res.OK, "events": res.Value, "error": res.Error})
}
