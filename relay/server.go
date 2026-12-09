package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// ---- state ----

type ExtensionConn struct {
	conn         *websocket.Conn
	mu           sync.Mutex
	paired       bool
	browser      string
	protocol     int
	capabilities []string
}

type Server struct {
	port        int
	configDir   string
	mu          sync.Mutex
	ext         *ExtensionConn
	exts        map[string]*ExtensionConn
	pairingCode string
	forcePair   bool
	pending     map[string]chan CommandResult
	pendingMu   sync.Mutex
}

type CommandResult struct {
	HTML     string `json:"html,omitempty"`
	FinalURL string `json:"final_url,omitempty"`
	Status   int    `json:"status,omitempty"`
	Error    string `json:"error,omitempty"`
	Value    any    `json:"value,omitempty"`
	Tabs     any    `json:"tabs,omitempty"`
	OK       bool   `json:"ok"`
}

type Command struct {
	ID     string         `json:"id"`
	Action string         `json:"action"`
	Params map[string]any `json:"params,omitempty"`
}

type WSMessage struct {
	Type         string         `json:"type"` // "command", "result", "pair", "hello"
	Protocol     int            `json:"protocol,omitempty"`
	Capabilities []string       `json:"capabilities,omitempty"`
	ID           string         `json:"id,omitempty"`
	Action       string         `json:"action,omitempty"`
	Params       map[string]any `json:"params,omitempty"`
	Code         string         `json:"code,omitempty"`
	Result       *CommandResult `json:"result,omitempty"`
	Browser      string         `json:"browser,omitempty"`
	Token        string         `json:"token,omitempty"`
	Nonce        string         `json:"nonce,omitempty"`
	Proof        string         `json:"proof,omitempty"`
	Error        string         `json:"error,omitempty"`
}

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if !validateExtensionOrigin(origin) {
			log.Printf("rejected extension websocket origin: %q", origin)
			return false
		}
		return true
	},
}

func NewServer(port int, configDir string) *Server {
	s := &Server{
		port:      port,
		configDir: configDir,
		pending:   make(map[string]chan CommandResult),
		exts:      make(map[string]*ExtensionConn),
	}
	s.loadPairingCode()
	return s
}

func (s *Server) loadPairingCode() {
	path := filepath.Join(s.configDir, "pairing_code")
	if pairingCodeFresh(s.configDir) {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			s.pairingCode = string(data)
			return
		}
	}
	s.pairingCode = generateCode()
	os.WriteFile(path, []byte(s.pairingCode), 0600)
	stampPairingCode(s.configDir)
}

func generateCode() string { return generateRandomCode() }

func (s *Server) Run() error {
	mux := http.NewServeMux()
	wrap := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if err := validateHTTPRequest(r); err != nil {
				writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("/ws", wrap(s.handleWS))
	mux.HandleFunc("/fetch", wrap(s.handleFetch))
	mux.HandleFunc("/handoff", wrap(s.handleHandoff))
	mux.HandleFunc("/tabs", wrap(s.handleTabs))
	mux.HandleFunc("/eval", wrap(s.handleEval))
	mux.HandleFunc("/navigate", wrap(s.handleNavigate))
	mux.HandleFunc("/wait_for", wrap(s.handleWaitFor))
	mux.HandleFunc("/snapshot", wrap(s.handleSnapshot))
	mux.HandleFunc("/input", wrap(s.handleInput))
	mux.HandleFunc("/screenshot", wrap(s.handleScreenshot))
	mux.HandleFunc("/console", wrap(s.handleConsole))
	mux.HandleFunc("/network", wrap(s.handleNetwork))
	mux.HandleFunc("/version", wrap(s.handleVersion))
	mux.HandleFunc("/doctor", wrap(s.handleDoctor))
	mux.HandleFunc("/status", wrap(s.handleStatus))
	mux.HandleFunc("/pair", wrap(s.handlePair))
	mux.HandleFunc("/pair/force", wrap(s.handleForcePair))
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.Write([]byte("ok"))
	})

	addr := fmt.Sprintf("127.0.0.1:%d", s.port)
	return http.ListenAndServe(addr, mux)
}

// ---- WebSocket handler ----

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("ws upgrade error: %v", err)
		return
	}

	// Challenge first so the extension proves it holds the paired token for
	// this exact relay endpoint; a token stolen by another port cannot replay.
	nonce := randomChallenge()
	conn.WriteJSON(WSMessage{Type: "challenge", Nonce: nonce})

	var hello WSMessage
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err := conn.ReadJSON(&hello); err != nil {
		conn.Close()
		return
	}
	conn.SetReadDeadline(time.Time{})
	log.Printf("ws hello: type=%s browser=%s has_proof=%v", hello.Type, hello.Browser, hello.Proof != "")

	endpoint := fmt.Sprintf("127.0.0.1:%d/extension", s.port)
	if hello.Type == "pair" {
		if !pairingCodeFresh(s.configDir) || !secretEqual(hello.Code, s.pairingCode) {
			conn.WriteJSON(WSMessage{Type: "error", Error: "invalid or expired pairing code"})
			conn.Close()
			return
		}
		token := randomToken()
		browser := hello.Browser
		if browser == "" {
			browser = "Chrome"
		}
		if token == "" || saveTokenFor(s.configDir, browser, token) != nil {
			conn.WriteJSON(WSMessage{Type: "error", Error: "could not create session token"})
			conn.Close()
			return
		}
		conn.WriteJSON(WSMessage{Type: "paired", Token: token})
	} else if hello.Type == "hello" {
		s.mu.Lock()
		force := s.forcePair
		s.forcePair = false
		s.mu.Unlock()
		verified, ok := verifyProof(s.configDir, endpoint, nonce, hello.Proof, hello.Browser)
		if force {
			verified = hello.Browser
			if verified == "" {
				verified = "Chrome"
			}
			ok = true
		}
		if !ok {
			conn.WriteJSON(WSMessage{Type: "error", Error: "pairing required"})
			conn.Close()
			return
		}
		if force {
			token := randomToken()
			if token == "" || saveTokenFor(s.configDir, verified, token) != nil {
				conn.WriteJSON(WSMessage{Type: "error", Error: "could not create session token"})
				conn.Close()
				return
			}
			conn.WriteJSON(WSMessage{Type: "paired", Token: token})
		} else {
			hello.Browser = verified
		}
	} else {
		conn.WriteJSON(WSMessage{Type: "error", Error: "pairing required"})
		conn.Close()
		return
	}

	ext := &ExtensionConn{
		conn: conn, paired: true, browser: hello.Browser,
		protocol: hello.Protocol, capabilities: hello.Capabilities,
	}
	if hello.Browser == "" {
		ext.browser = "Chrome"
	}

	s.mu.Lock()
	name := ext.browser
	if previous := s.exts[name]; previous != nil && previous.conn != nil {
		previous.conn.Close()
	}
	s.exts[name] = ext
	if s.ext == nil {
		s.ext = ext
	}
	s.mu.Unlock()

	log.Printf("extension connected: %s", ext.browser)

	// read loop
	for {
		var msg WSMessage
		if err := conn.ReadJSON(&msg); err != nil {
			log.Printf("ws read error: %v", err)
			break
		}
		if msg.Type == "ping" {
			// keepalive from extension, ignore
			continue
		}
		if msg.Type == "result" {
			s.pendingMu.Lock()
			ch, ok := s.pending[msg.ID]
			if ok {
				delete(s.pending, msg.ID)
				s.pendingMu.Unlock()
				res := CommandResult{OK: true}
				if msg.Result != nil {
					res = *msg.Result
				}
				ch <- res
			} else {
				s.pendingMu.Unlock()
			}
		}
	}

	// cleanup
	s.mu.Lock()
	if s.exts[ext.browser] == ext {
		delete(s.exts, ext.browser)
	}
	if s.ext == ext {
		s.ext = nil
		for _, other := range s.exts {
			s.ext = other
			break
		}
	}
	s.mu.Unlock()
	conn.Close()
	log.Printf("extension disconnected")
}

// ---- HTTP handlers ----

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := map[string]any{
		"connected": false,
		"browser":   "",
		"paired":    false,
		"version":   version,
	}
	if s.ext != nil {
		status["connected"] = true
		status["browser"] = s.ext.browser
		status["paired"] = s.ext.paired
		status["protocol"] = s.ext.protocol
		status["capabilities"] = s.ext.capabilities
	}
	names := []string{}
	for name := range s.exts {
		names = append(names, name)
	}
	sort.Strings(names)
	status["browsers"] = names
	writeJSON(w, status)
}

func (s *Server) handlePair(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		writeJSON(w, map[string]string{"code": s.pairingCode})
		return
	}
	// POST: verify code
	var body struct {
		Code string `json:"code"`
	}
	json.NewDecoder(r.Body).Decode(&body)
	if body.Code != s.pairingCode {
		writeJSON(w, map[string]any{"ok": false, "error": "invalid code"})
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleFetch(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST only", 405)
		return
	}
	var req struct {
		URL       string `json:"url"`
		WaitUntil string `json:"wait_until"`
		TimeoutMs int    `json:"timeout_ms"`
		Selector  string `json:"selector"`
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
	if req.TimeoutMs == 0 {
		req.TimeoutMs = 30000
	}

	// Wait up to 5s for the extension to connect (MV3 service worker may be
	// reconnecting after being suspended by Chrome).
	var ext *ExtensionConn
	for i := 0; i < 50; i++ {
		s.mu.Lock()
		ext = s.ext
		s.mu.Unlock()
		if ext != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if ext == nil {
		writeJSON(w, map[string]any{
			"ok":    false,
			"error": "no extension connected. Ensure the browser-api extension is installed and paired.",
		})
		return
	}

	// send command
	id := fmt.Sprintf("cmd-%d", time.Now().UnixNano())
	ch := make(chan CommandResult, 1)
	s.pendingMu.Lock()
	s.pending[id] = ch
	s.pendingMu.Unlock()

	cmd := Command{
		ID:     id,
		Action: "fetch",
		Params: map[string]any{
			"url":        req.URL,
			"wait_until": req.WaitUntil,
			"timeout_ms": req.TimeoutMs,
			"selector":   req.Selector,
		},
	}
	data, _ := json.Marshal(WSMessage{Type: "command", ID: id, Action: "fetch", Params: cmd.Params})
	ext.mu.Lock()
	err := ext.conn.WriteJSON(WSMessage{Type: "command", ID: id, Action: "fetch", Params: cmd.Params})
	ext.mu.Unlock()
	if err != nil {
		s.pendingMu.Lock()
		delete(s.pending, id)
		s.pendingMu.Unlock()
		writeJSON(w, map[string]any{"ok": false, "error": "write failed: " + err.Error()})
		return
	}
	_ = data

	// wait for result
	select {
	case res := <-ch:
		out := map[string]any{
			"ok":        res.OK,
			"html":      res.HTML,
			"final_url": res.FinalURL,
			"status":    res.Status,
			"error":     res.Error,
		}
		if res.Status == 429 {
			out["rate_limited"] = true
			out["error_signal"] = errorInfo("rate limited: HTTP 429")
		}
		writeJSON(w, out)
	case <-time.After(time.Duration(req.TimeoutMs+5000) * time.Millisecond):
		s.pendingMu.Lock()
		delete(s.pending, id)
		s.pendingMu.Unlock()
		writeJSON(w, map[string]any{"ok": false, "error": "timeout waiting for extension"})
	}
}

// ---- generic tab-scoped command plumbing (extracted from OpenCode Browse) ----

const errNotConnected = "browser-api extension is not connected. Check the extension icon, then retry."
const errUnresponsive = "The browser isn't answering (asleep, frozen or very busy). Wake it or wait a moment, then try again."

// sendCommand dispatches one command to the paired extension and waits for its result.
// Every browser primitive uses it, so timeouts and pending cleanup behave the same way.
func (s *Server) sendCommand(action string, params map[string]any, timeoutMs int) (CommandResult, error) {
	s.mu.Lock()
	ext := s.ext
	if name, ok := params["browser"].(string); ok && name != "" {
		if chosen := s.exts[name]; chosen != nil {
			ext = chosen
		}
	}
	s.mu.Unlock()
	if ext == nil {
		return CommandResult{}, fmt.Errorf("%s", errNotConnected)
	}
	release, limErr := acquireLimit(limitKey(params))
	if limErr != nil {
		return CommandResult{}, limErr
	}
	defer release()
	if timeoutMs <= 0 {
		timeoutMs = 30000
	}
	id := fmt.Sprintf("cmd-%d", time.Now().UnixNano())
	ch := make(chan CommandResult, 1)
	s.pendingMu.Lock()
	s.pending[id] = ch
	s.pendingMu.Unlock()
	defer func() {
		s.pendingMu.Lock()
		delete(s.pending, id)
		s.pendingMu.Unlock()
	}()

	ext.mu.Lock()
	err := ext.conn.WriteJSON(WSMessage{Type: "command", ID: id, Action: action, Params: params})
	ext.mu.Unlock()
	if err != nil {
		return CommandResult{}, fmt.Errorf("write failed: %w", err)
	}
	select {
	case res := <-ch:
		return res, nil
	case <-time.After(time.Duration(timeoutMs+5000) * time.Millisecond):
		return CommandResult{}, fmt.Errorf("%s", errUnresponsive)
	}
}

// handleTabs gives clients persistent, background tabs so commands can be chained.
func (s *Server) handleTabs(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST only", 405)
		return
	}
	var req struct {
		Client   string `json:"client"`
		Browser  string `json:"browser"`
		Action   string `json:"action"`
		URL      string `json:"url"`
		TabID    any    `json:"tab_id"`
		Profile  string `json:"profile"`
		ReadOnly bool   `json:"read_only"`
		KeepOpen bool   `json:"keep_open"`
		Timeout  int    `json:"timeout_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "bad request: " + err.Error()})
		return
	}
	if req.Action == "" {
		req.Action = "list"
	}
	res, err := s.sendCommand("tabs", map[string]any{
		"client": clientParam(req.Client), "browser": req.Browser, "action": req.Action,
		"url": req.URL, "tab_id": req.TabID,
		"profile": req.Profile, "read_only": req.ReadOnly, "keep_open": req.KeepOpen,
	}, req.Timeout)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": res.OK, "tabs": res.Tabs, "error": res.Error})
}

// handleEval runs a JS expression in a held tab and returns a JSON-safe value.
func (s *Server) handleEval(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST only", 405)
		return
	}
	var req struct {
		Client     string `json:"client"`
		Browser    string `json:"browser"`
		TabID      any    `json:"tab_id"`
		Expression string `json:"expression"`
		Timeout    int    `json:"timeout_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "bad request: " + err.Error()})
		return
	}
	if req.Expression == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "expression required"})
		return
	}
	res, err := s.sendCommand("eval", map[string]any{
		"client": clientParam(req.Client), "browser": req.Browser,
		"tab_id": req.TabID, "expression": req.Expression,
	}, req.Timeout)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": res.OK, "value": res.Value, "error": res.Error})
}

// ---- helpers ----

func (s *Server) handleHandoff(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST only", 405)
		return
	}
	var req struct {
		TabID   any    `json:"tab_id"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "bad request: " + err.Error()})
		return
	}

	s.mu.Lock()
	ext := s.ext
	s.mu.Unlock()
	if ext == nil {
		// Wait up to 5s
		for i := 0; i < 50; i++ {
			time.Sleep(100 * time.Millisecond)
			s.mu.Lock()
			ext = s.ext
			s.mu.Unlock()
			if ext != nil {
				break
			}
		}
	}
	if ext == nil {
		writeJSON(w, map[string]any{"ok": false, "error": "no extension connected"})
		return
	}

	id := fmt.Sprintf("handoff-%d", time.Now().UnixNano())
	ch := make(chan CommandResult, 1)
	s.pendingMu.Lock()
	s.pending[id] = ch
	s.pendingMu.Unlock()

	params := map[string]any{"message": req.Message}
	if req.TabID != nil {
		params["tab_id"] = req.TabID
	}

	ext.mu.Lock()
	err := ext.conn.WriteJSON(WSMessage{Type: "command", ID: id, Action: "handoff", Params: params})
	ext.mu.Unlock()
	if err != nil {
		s.pendingMu.Lock()
		delete(s.pending, id)
		s.pendingMu.Unlock()
		writeJSON(w, map[string]any{"ok": false, "error": "write failed: " + err.Error()})
		return
	}

	select {
	case res := <-ch:
		writeJSON(w, map[string]any{
			"ok":      res.OK,
			"outcome": res.HTML, // reuse field for outcome
			"error":   res.Error,
		})
	case <-time.After(300 * time.Second):
		s.pendingMu.Lock()
		delete(s.pending, id)
		s.pendingMu.Unlock()
		writeJSON(w, map[string]any{"ok": false, "error": "handoff timed out"})
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	if m, ok := v.(map[string]any); ok && m["ok"] == false {
		if message, ok := m["error"].(string); ok && message != "" {
			m["error"] = errorInfo(message)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// ---- status check (for CLI) ----

type StatusInfo struct {
	Extension string
	Browser   string
	Paired    bool
}

func CheckStatus(port int) (StatusInfo, error) {
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/status", port))
	if err != nil {
		return StatusInfo{}, err
	}
	defer resp.Body.Close()
	var data map[string]any
	json.NewDecoder(resp.Body).Decode(&data)
	info := StatusInfo{}
	if v, ok := data["connected"].(bool); ok && v {
		info.Extension = "connected"
	} else {
		info.Extension = "not connected"
	}
	if v, ok := data["browser"].(string); ok {
		info.Browser = v
	}
	if v, ok := data["paired"].(bool); ok {
		info.Paired = v
	}
	return info, nil
}

func GeneratePairingCode(port int) (string, error) {
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/pair", port))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var data map[string]string
	json.NewDecoder(resp.Body).Decode(&data)
	return data["code"], nil
}

// handleForcePair lets a local tool pair the next extension connection after
// validating the same one-time code the Options page would ask for.
func (s *Server) handleForcePair(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST only", 405)
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "bad request: " + err.Error()})
		return
	}
	if !secretEqual(req.Code, s.pairingCode) {
		writeJSON(w, map[string]any{"ok": false, "error": "invalid pairing code"})
		return
	}
	s.mu.Lock()
	s.forcePair = true
	s.mu.Unlock()
	writeJSON(w, map[string]any{"ok": true, "message": "extension will pair on its next reconnect"})
}

func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ext := s.ext
	browsers := make([]string, 0, len(s.exts))
	for name := range s.exts {
		browsers = append(browsers, name)
	}
	code := s.pairingCode
	s.mu.Unlock()
	sort.Strings(browsers)
	_, tokenErr := os.ReadFile(tokenPath(s.configDir))
	limits.Lock()
	global, siteSlots, maxGlobal, pace := limits.global, limits.siteSlots, limits.maxGlobal, limits.pace
	limits.Unlock()
	writeJSON(w, map[string]any{
		"ok": true,
		"checks": map[string]any{
			"relay":       "ok",
			"extension":   map[string]any{"connected": ext != nil, "browsers": browsers},
			"pairing":     map[string]any{"code_fresh": pairingCodeFresh(s.configDir), "code": code, "token": tokenErr == nil},
			"protocol":    map[string]any{"version": protocolVersion, "capabilities": protocolCapabilities},
			"limits":      map[string]any{"in_flight": global, "site_slots": siteSlots, "global_slots": maxGlobal, "pace_ms": pace.Milliseconds()},
			"error_codes": []string{"BAD_INPUT", "NEED_SETUP", "NEED_LOGIN", "PLATFORM_BLOCKED", "RATE_LIMITED", "BUSY", "TIMEOUT", "UPSTREAM_BROKEN", "STALE_REF", "READ_ONLY"},
		},
	})
}
