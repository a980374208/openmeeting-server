package securetools

import (
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

func IsLegacyHash(storedHash string) bool {
	return !strings.HasPrefix(storedHash, "$2a$") &&
		!strings.HasPrefix(storedHash, "$2b$") &&
		!strings.HasPrefix(storedHash, "$2y$")
}

func HashPassword(password string) (string, error) {
	hashed, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(hashed), err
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
