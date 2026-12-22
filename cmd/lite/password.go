package main

import (
	"crypto/rand"
	"encoding/base64"
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"
	"log"
	"os"
	"strings"
)

const argonPrefix = "$argon2id$v=19$m=19456,t=2,p=1$"

func passwordHash(raw string, salt []byte) string {
	if salt == nil {
		salt = make([]byte, 16)
		rand.Read(salt)
	}
	enc := base64.RawStdEncoding
	digest := argon2.IDKey([]byte(raw), salt, 2, 19456, 1, 32)
	return argonPrefix + enc.EncodeToString(salt) + "$" + enc.EncodeToString(digest)
}
func matches(raw, saved string) bool {
	if strings.HasPrefix(saved, "$2") {
		return len(raw) <= 72 && bcrypt.CompareHashAndPassword([]byte(saved), []byte(raw)) == nil
	}
	if !strings.HasPrefix(saved, argonPrefix) {
		return false
	}
	part, _, ok := strings.Cut(strings.TrimPrefix(saved, argonPrefix), "$")
	salt, e := base64.RawStdEncoding.DecodeString(part)
	return ok && e == nil && len(salt) == 16 && same(passwordHash(raw, salt), saved)
}
func savePassword(hash string) error {
	if err := os.WriteFile("password.tmp", []byte(hash), 0600); err != nil {
		return err
	}
	return os.Rename("password.tmp", "password")
}
func loadPassword() string {
	b, e := os.ReadFile("password")
	if e != nil {
		log.Fatal("missing password file")
	}
	s := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if strings.HasPrefix(s, "$2") || strings.HasPrefix(s, argonPrefix) {
		return s
	}
	if len([]rune(s)) < 7 || strings.HasPrefix(s, "$argon") {
		log.Fatal("invalid initial password")
	}
	h := passwordHash(s, nil)
	if savePassword(h) != nil {
		log.Fatal("password migration failed")
	}
	return h
}
