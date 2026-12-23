package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func resetTunnelForTest(t *testing.T) {
	t.Helper()
	stopTunnel()
	tunnelMu.Lock()
	tunnelCfg = tunnelConfig{}
	tunnelState = "stopped"
	tunnelURL = ""
	tunnelErr = ""
	tunnelLocal = "http://127.0.0.1:7864"
	tunnelMu.Unlock()
	t.Cleanup(func() {
		stopTunnel()
		tunnelMu.Lock()
		tunnelCfg = tunnelConfig{}
		tunnelState = "stopped"
		tunnelURL = ""
		tunnelErr = ""
		tunnelMu.Unlock()
	})
}

func TestNormalizeDomain(t *testing.T) {
	cases := map[string]string{
		"":                        "",
		"  ":                      "",
		"api.example.com":         "https://api.example.com",
		"https://api.example.com/": "https://api.example.com",
		"http://test.local///":    "http://test.local",
	}
	for in, want := range cases {
		if got := normalizeDomain(in); got != want {
			t.Fatalf("normalizeDomain(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseTunnelLogLine(t *testing.T) {
	resetTunnelForTest(t)
	tunnelMu.Lock()
	gen := tunnelGen
	tunnelMu.Unlock()

	parseTunnelLogLine(gen, false, "2026-12-22T12:00:00Z INF |  https://cool-cat-123.trycloudflare.com  |")
	snap := tunnelSnapshot()
	if snap["state"] != "running" || snap["url"] != "https://cool-cat-123.trycloudflare.com" {
		t.Fatalf("unexpected quick tunnel snapshot: %#v", snap)
	}

	resetTunnelForTest(t)
	tunnelMu.Lock()
	tunnelCfg = tunnelConfig{Enabled: true, Token: "secret-tok", Domain: "https://api.example.com"}
	gen = tunnelGen
	tunnelMu.Unlock()

	parseTunnelLogLine(gen, true, "2026-12-22T12:00:01Z INF Registered tunnel connection connIndex=0")
	snap = tunnelSnapshot()
	if snap["state"] != "running" || snap["mode"] != "token" || snap["url"] != "https://api.example.com" || snap["hasToken"] != true {
		t.Fatalf("unexpected token tunnel snapshot: %#v", snap)
	}
	if _, leaked := snap["token"]; leaked {
		t.Fatal("tunnelSnapshot must not expose raw token")
	}
}

func TestTunnelConfigPersistenceAndHandler(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
	resetTunnelForTest(t)

	// Prepare authenticated admin session.
	mu.Lock()
	prevEmail, prevPass, prevSession, prevUntil := adminEmail, pass, session, until
	adminEmail = "admin@example.com"
	pass = passwordHash("password123", nil)
	session = "test-session-token"
	until = time.Now().Add(time.Hour)
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		adminEmail, pass, session, until = prevEmail, prevPass, prevSession, prevUntil
		mu.Unlock()
	})

	// Unauthenticated request must fail with 401.
	req := httptest.NewRequest(http.MethodPost, "/tunnel", nil)
	req.Header.Set("X-Lite", "1")
	rec := httptest.NewRecorder()
	serve(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /tunnel status = %d, want 401", rec.Code)
	}

	// Authenticated status query.
	req = httptest.NewRequest(http.MethodPost, "/tunnel", nil)
	req.Header.Set("X-Lite", "1")
	req.AddCookie(&http.Cookie{Name: "wbLite", Value: session})
	rec = httptest.NewRecorder()
	serve(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET-like /tunnel status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// Save token + domain with enabled=false (avoids spawning cloudflared during unit test).
	req = httptest.NewRequest(http.MethodPost, "/tunnel", strings.NewReader(`{"enabled":false,"token":"my-secret-token","domain":"api.example.com"}`))
	req.Header.Set("X-Lite", "1")
	req.AddCookie(&http.Cookie{Name: "wbLite", Value: session})
	rec = httptest.NewRecorder()
	serve(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save /tunnel status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "my-secret-token") {
		t.Fatal("response leaked raw tunnel token")
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["hasToken"] != true || body["domain"] != "https://api.example.com" || body["mode"] != "token" {
		t.Fatalf("unexpected saved snapshot: %#v", body)
	}

	// Reload from disk and verify persistence.
	tunnelMu.Lock()
	tunnelCfg = tunnelConfig{}
	tunnelMu.Unlock()
	loadTunnelConfig()
	snap := tunnelSnapshot()
	if snap["hasToken"] != true || snap["domain"] != "https://api.example.com" {
		t.Fatalf("reloaded snapshot mismatch: %#v", snap)
	}

	// Clear token should revert to quick mode.
	req = httptest.NewRequest(http.MethodPost, "/tunnel", strings.NewReader(`{"enabled":false,"clearToken":true,"domain":""}`))
	req.Header.Set("X-Lite", "1")
	req.AddCookie(&http.Cookie{Name: "wbLite", Value: session})
	rec = httptest.NewRecorder()
	serve(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("clearToken /tunnel status = %d", rec.Code)
	}
	snap = tunnelSnapshot()
	if snap["hasToken"] != false || snap["mode"] != "quick" || snap["domain"] != "" {
		t.Fatalf("cleared snapshot mismatch: %#v", snap)
	}
}
