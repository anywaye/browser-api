package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// validateExtensionOrigin accepts only Chromium extension origins. If
// BROWSER_API_EXTENSION_ORIGINS is set, it is a comma/space list of allowed
// chrome-extension:// origins (or bare 32-character ids).
func validateExtensionOrigin(origin string) bool {
	if !strings.HasPrefix(origin, "chrome-extension://") {
		return false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(origin, "chrome-extension://"), "/")
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if c < 'a' || c > 'p' {
			return false
		}
	}
	allowed := os.Getenv("BROWSER_API_EXTENSION_ORIGINS")
	if allowed == "" {
		return true
	}
	for _, token := range strings.FieldsFunc(allowed, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		token = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(token), "chrome-extension://"), "/")
		if subtle.ConstantTimeCompare([]byte(token), []byte(id)) == 1 {
			return true
		}
	}
	return false
}

// validateHTTPRequest blocks DNS-rebinding style requests from other websites.
func validateHTTPRequest(r *http.Request) error {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
	default:
		return fmt.Errorf("invalid Host header")
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return fmt.Errorf("cross-origin browser request")
	}
	return nil
}

func generateRandomCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return fmt.Sprintf("%06d", os.Getpid()%1000000)
	}
	return fmt.Sprintf("%06d", n.Int64())
}

func randomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func tokenPath(configDir string) string { return filepath.Join(configDir, "token") }

func saveToken(configDir, token string) error {
	return os.WriteFile(tokenPath(configDir), []byte(token), 0600)
}

func readToken(configDir string) (string, error) {
	data, err := os.ReadFile(tokenPath(configDir))
	return string(data), err
}

func secretEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// ---- per-browser pairing tokens and endpoint-bound HMAC proofs ----

const pairingCodeTTL = 10 * 60 // seconds

func tokensPath(configDir string) string { return filepath.Join(configDir, "tokens.json") }

func loadTokens(configDir string) map[string]string {
	out := map[string]string{}
	if data, err := os.ReadFile(tokensPath(configDir)); err == nil {
		_ = json.Unmarshal(data, &out)
	}
	// Migrate the single-token file from the previous format.
	if len(out) == 0 {
		if token, err := readToken(configDir); err == nil && token != "" {
			out["Chrome"] = token
			_ = saveTokens(configDir, out)
		}
	}
	return out
}

func saveTokens(configDir string, tokens map[string]string) error {
	data, err := json.Marshal(tokens)
	if err != nil {
		return err
	}
	return os.WriteFile(tokensPath(configDir), data, 0600)
}

func saveTokenFor(configDir, browser, token string) error {
	tokens := loadTokens(configDir)
	tokens[browser] = token
	return saveTokens(configDir, tokens)
}

func randomChallenge() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hmacProof(token, message string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(message))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// verifyProof checks an endpoint-bound proof against every paired browser token.
func verifyProof(configDir, endpoint, nonce, proof, browserHint string) (string, bool) {
	message := nonce + "|" + endpoint
	tokens := loadTokens(configDir)
	if browserHint != "" {
		if token, ok := tokens[browserHint]; ok && secretEqual(hmacProof(token, message), proof) {
			return browserHint, true
		}
		return "", false
	}
	for name, token := range tokens {
		if secretEqual(hmacProof(token, message), proof) {
			return name, true
		}
	}
	return "", false
}

func pairingCodeStamp(configDir string) string { return filepath.Join(configDir, "pairing_code_at") }

func pairingCodeFresh(configDir string) bool {
	data, err := os.ReadFile(pairingCodeStamp(configDir))
	if err != nil {
		return false
	}
	stamp, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	return err == nil && time.Now().Unix()-stamp < pairingCodeTTL
}

func stampPairingCode(configDir string) {
	_ = os.WriteFile(pairingCodeStamp(configDir), []byte(strconv.FormatInt(time.Now().Unix(), 10)), 0600)
}
