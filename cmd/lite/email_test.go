package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestChangeEmail(t *testing.T) {
	t.Chdir(t.TempDir())
	oldEmail, oldSession, oldPass, oldUntil := adminEmail, session, pass, until
	t.Cleanup(func() { adminEmail, session, pass, until = oldEmail, oldSession, oldPass, oldUntil })
	adminEmail, session, pass, until = "first@example.org", "local", passwordHash("test-only", nil), time.Now().Add(time.Hour)
	send := func(path, body string) int {
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("X-Lite", "1")
		req.AddCookie(&http.Cookie{Name: "wbLite", Value: "local"})
		w := httptest.NewRecorder()
		serve(w, req)
		return w.Code
	}
	if send("/email", `{"current":"test-only","email":"bad"}`) != 400 {
		t.Fatal("invalid email accepted")
	}
	if send("/email", `{"current":"test-only","email":"second@example.org"}`) != 200 || send("/status", "") != 401 {
		t.Fatal("session not revoked")
	}
	b, err := os.ReadFile("admin-email")
	if err != nil || string(b) != "second@example.org" {
		t.Fatal("not saved")
	}
	if send("/login", `{"email":"first@example.org","password":"test-only"}`) != 401 || send("/login", `{"email":"second@example.org","password":"test-only"}`) != 200 {
		t.Fatal("login")
	}
}
