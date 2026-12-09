package main

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Concurrency limits borrowed from Agent Reach's dispatch model: a few queries
// per site, a shared global ceiling, optional pacing between searches on one
// site, and a bounded queue that reports BUSY instead of retrying forever.
type limitState struct {
	sync.Mutex
	global    int
	perSite   map[string]int
	lastStart map[string]time.Time
	siteSlots int
	maxGlobal int
	pace      time.Duration
	wait      time.Duration
}

var limits = func() *limitState {
	intEnv := func(name string, fallback int) int {
		if raw := os.Getenv(name); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				return n
			}
		}
		return fallback
	}
	paceMs := intEnv("BROWSER_API_PACE_MS", 0)
	return &limitState{
		perSite:   map[string]int{},
		lastStart: map[string]time.Time{},
		siteSlots: intEnv("BROWSER_API_SITE_SLOTS", 2),
		maxGlobal: intEnv("BROWSER_API_GLOBAL_SLOTS", 4),
		pace:      time.Duration(paceMs) * time.Millisecond,
		wait:      time.Duration(intEnv("BROWSER_API_QUEUE_WAIT_MS", 120000)) * time.Millisecond,
	}
}()

func limitKey(params map[string]any) string {
	if raw, ok := params["url"].(string); ok && raw != "" {
		if parsed, err := url.Parse(raw); err == nil && parsed.Hostname() != "" {
			return parsed.Hostname()
		}
	}
	if client, ok := params["client"].(string); ok && client != "" {
		return "client:" + client
	}
	return "local"
}

func acquireLimit(key string) (func(), error) {
	deadline := time.Now().Add(limits.wait)
	for {
		limits.Lock()
		now := time.Now()
		last := limits.lastStart[key]
		canStart := limits.global < limits.maxGlobal &&
			limits.perSite[key] < limits.siteSlots &&
			(limits.pace == 0 || last.IsZero() || now.Sub(last) >= limits.pace)
		if canStart {
			limits.global++
			limits.perSite[key]++
			limits.lastStart[key] = now
			limits.Unlock()
			return func() {
				limits.Lock()
				limits.global--
				limits.perSite[key]--
				limits.Unlock()
			}, nil
		}
		limits.Unlock()
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("BUSY: browser queue full for %s", key)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// errorInfo maps relay messages to the stable codes clients can branch on.
func errorInfo(message string) map[string]any {
	lower := strings.ToLower(message)
	code := "UPSTREAM_BROKEN"
	hint := "The browser command failed. Inspect the result before retrying."
	switch {
	case strings.Contains(lower, "unknown tab_id") || strings.Contains(lower, "bad request") || strings.Contains(lower, "required"):
		code, hint = "BAD_INPUT", "Check the tool input and retry."
	case strings.Contains(lower, "stale_ref"):
		code, hint = "STALE_REF", "Take a new snapshot before acting on an element ref."
	case strings.Contains(lower, "read_only"):
		code, hint = "READ_ONLY", "This tab refuses input commands; open a normal tab."
	case strings.Contains(lower, "busy") || strings.Contains(lower, "queue full"):
		code, hint = "BUSY", "Wait for a free browser slot; do not retry in a loop."
	case strings.Contains(lower, "timeout") || strings.Contains(lower, "did not answer"):
		code, hint = "TIMEOUT", "The browser did not answer in time; check it and retry once."
	case strings.Contains(lower, "not connected") || strings.Contains(lower, "pairing"):
		code, hint = "NEED_SETUP", "Check the extension connection and pairing state."
	case strings.Contains(lower, "captcha") || strings.Contains(lower, "verify you are human") || strings.Contains(lower, "platform blocked"):
		code, hint = "PLATFORM_BLOCKED", "Stop automation; the user must resolve the challenge in the official page."
	case strings.Contains(lower, "rate limit") || strings.Contains(lower, "http 429"):
		code, hint = "RATE_LIMITED", "Respect the retry window; do not switch backends."
	case strings.Contains(lower, "login") || strings.Contains(lower, "logged") || strings.Contains(lower, "ct0 cookie"):
		code, hint = "NEED_LOGIN", "The user must log in themselves; never ask for a password."
	}
	return map[string]any{"code": code, "message": message, "hint": hint}
}
