package securetools

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

func generateSalt() string {
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return ""
	}
	for i := range buf {
		buf[i] = charset[int(buf[i])%len(charset)]
	}
	return string(buf)
}

func IsLegacyHash(storedHash string) bool {
	return !strings.HasPrefix(storedHash, "$2a$") &&
		!strings.HasPrefix(storedHash, "$2b$") &&
		!strings.HasPrefix(storedHash, "$2y$")
}

func HashPassword(password string) (string, string) {
	hashed, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err == nil {
		return string(hashed), ""
	}
	// Fallback only if bcrypt unexpectedly fails on oversized/invalid input.
	salt := generateSalt()
	sum := md5.Sum([]byte(password + salt))
	return hex.EncodeToString(sum[:]), salt
}

func VerifyPassword(password, salt string) string {
	hashed := md5.Sum([]byte(password + salt))
	return hex.EncodeToString(hashed[:])
}

func CheckPassword(rawPassword, storedHash, salt string) bool {
	if storedHash == "" {
		return false
	}
	if !IsLegacyHash(storedHash) {
		return bcrypt.CompareHashAndPassword([]byte(storedHash), []byte(rawPassword)) == nil
	}
	expected := VerifyPassword(rawPassword, salt)
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(storedHash)), []byte(expected)) == 1
}
