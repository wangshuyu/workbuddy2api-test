package main

import (
	"golang.org/x/crypto/bcrypt"
	"os"
	"strings"
	"testing"
)

func TestPasswordMigration(t *testing.T) {
	t.Chdir(t.TempDir())
	const raw = "fixture-only-2026"
	if err := os.WriteFile("password", []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	hash := loadPassword()
	if !strings.HasPrefix(hash, argonPrefix) || strings.Contains(hash, raw) || !matches(raw, hash) || matches("wrong", hash) {
		t.Fatal("migration")
	}
	if hash == passwordHash(raw, nil) {
		t.Fatal("repeated salt")
	}
	if hash != loadPassword() {
		t.Fatal("restart")
	}
	if err := savePassword(passwordHash("abcdef7", nil)); err != nil {
		t.Fatal(err)
	}
	if !matches("abcdef7", loadPassword()) || matches(raw, loadPassword()) {
		t.Fatal("password change")
	}
	prior, err := bcrypt.GenerateFromPassword([]byte(raw), bcrypt.MinCost)
	if err != nil || !matches(raw, string(prior)) {
		t.Fatal("legacy login")
	}
}
