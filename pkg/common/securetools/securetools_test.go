package securetools

import (
	"crypto/md5"
	"encoding/hex"
	"testing"
)

func TestHashAndCheckPassword_Bcrypt(t *testing.T) {
	hash, salt := HashPassword("s3cr3t-pass!")
	if hash == "" {
		t.Fatalf("expected non-empty hash")
	}
	if salt != "" {
		t.Fatalf("expected empty salt for bcrypt hash, got %q", salt)
	}
	if IsLegacyHash(hash) {
		t.Fatalf("expected bcrypt hash not to be marked legacy: %s", hash)
	}
	if !CheckPassword("s3cr3t-pass!", hash, salt) {
		t.Fatalf("expected correct password to verify")
	}
	if CheckPassword("wrong-pass", hash, salt) {
		t.Fatalf("expected wrong password to fail")
	}
	if CheckPassword("", "", "") {
		t.Fatalf("expected empty stored hash to fail")
	}
}

func TestCheckPassword_LegacyMD5Compat(t *testing.T) {
	raw := "legacy-pass"
	salt := "AbCdEf1234567890"
	sum := md5.Sum([]byte(raw + salt))
	legacyHash := hex.EncodeToString(sum[:])

	if !IsLegacyHash(legacyHash) {
		t.Fatalf("expected md5 hash to be marked legacy")
	}
	if !CheckPassword(raw, legacyHash, salt) {
		t.Fatalf("expected legacy md5 password to verify")
	}
	if CheckPassword("wrong", legacyHash, salt) {
		t.Fatalf("expected wrong password to fail legacy check")
	}
}
