package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestFirstRun(t *testing.T) {
	t.Chdir(t.TempDir())
	oldEmail, oldPass, oldKey, oldCode, oldEvents := adminEmail, pass, key, setupCode, events
	t.Cleanup(func() {
		adminEmail, pass, key, setupCode, events = oldEmail, oldPass, oldKey, oldCode, oldEvents
		needsSetup.Store(false)
	})
	if err := os.Mkdir("accounts", 0700); err != nil {
		t.Fatal(err)
	}
	if !prepareSetup("0.0.0.0:7864") || setupCode == "" {
		t.Fatal("bootstrap")
	}
	setup := func(code string) int {
		b := fmt.Sprintf(`{"email":"test@example.org","password":"example1","confirm":"example1","code":"%s"}`, code)
		req := httptest.NewRequest("POST", "/setup", strings.NewReader(b))
		req.Header.Set("X-Lite", "1")
		w := httptest.NewRecorder()
		serve(w, req)
		return w.Code
	}
	if setup("") != 403 || setup(setupCode) != 200 || setup(setupCode) != 409 {
		t.Fatal("setup access")
	}
	if key == "" || !matches("example1", loadPassword()) || prepareSetup("0.0.0.0:7864") {
		t.Fatal("persistence")
	}
}
func TestRelease(t *testing.T) {
	if !newer("v1.10.1", "v1.9.2") || newer("v1.0.0", "v1.0.0") || newer("v1.0.2/../../", "v1.0.1") {
		t.Fatal("version ordering")
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	f, _ := z.Create(binaryName())
	f.Write([]byte("contents"))
	z.Close()
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(buf.Bytes()))
	if _, err := unpack(buf.Bytes(), "bad"); err == nil {
		t.Fatal("digest")
	}
	if b, err := unpack(buf.Bytes(), digest); err != nil || string(b) != "contents" {
		t.Fatal("package", err)
	}
}
