package token

import (
	"github.com/golang-jwt/jwt/v4"
	"strings"
	"testing"
	"time"

	"github.com/openimsdk/tools/errs"
)

func TestCreateTokenProducesUniqueTokensRapidly(t *testing.T) {
	tok := New(1, "test-secret")
	t1, _, err := tok.CreateAccessToken(AccessClaims{UserID: "00000002", SessionID: "s"}, time.Hour)
	if err != nil {
		t.Fatalf("CreateToken #1 failed: %v", err)
	}
	t2, _, err := tok.CreateAccessToken(AccessClaims{UserID: "00000002", SessionID: "s"}, time.Hour)
	if err != nil {
		t.Fatalf("CreateToken #2 failed: %v", err)
	}
	if t1 == t2 {
		t.Fatalf("expected distinct JWTs for rapid logins of same userID, got identical token")
	}
	u1, err := tok.ParseAccessToken(t1)
	if err != nil || u1.UserID != "00000002" {
		t.Fatalf("GetToken(t1) = (%v, %v), want 00000002", u1, err)
	}
	u2, err := tok.ParseAccessToken(t2)
	if err != nil || u2.UserID != "00000002" {
		t.Fatalf("GetToken(t2) = (%v, %v), want 00000002", u2, err)
	}
}

func TestAccessTokenClaimsPreviousSecretRotationAndExpiry(t *testing.T) {
	oldTok := NewWithOptions(TokenOptions{
		Secret:  "old-weak-secret",
		Expires: 2 * time.Hour,
	})
	rawOld, expMs, err := oldTok.CreateAccessToken(AccessClaims{
		UserID:        "10000",
		SessionID:     "sess_1",
		DeviceID:      "dev_1",
		Platform:      "windows",
		PlatformGroup: "desktop",
		TokenVersion:  3,
		AuthEpoch:     2,
	}, time.Hour)
	if err != nil || expMs <= time.Now().UnixMilli() {
		t.Fatalf("CreateAccessToken failed: err=%v expMs=%d", err, expMs)
	}

	rotatedTok := NewWithOptions(TokenOptions{
		Secret:          "new-strong-secret",
		PreviousSecrets: []string{"old-weak-secret"},
		Expires:         2 * time.Hour,
	})
	claims, err := rotatedTok.ParseAccessToken(rawOld)
	if err != nil {
		t.Fatalf("expected previous secret fallback to verify old token, got %v", err)
	}
	if claims.UserID != "10000" || claims.SessionID != "sess_1" || claims.DeviceID != "dev_1" ||
		claims.Platform != "windows" || claims.PlatformGroup != "desktop" ||
		claims.TokenVersion != 3 || claims.AuthEpoch != 2 || claims.TokenType != "access" {
		t.Fatalf("unexpected parsed claims: %+v", claims)
	}

	expiredStr, _, err := rotatedTok.CreateAccessToken(AccessClaims{UserID: "10000", SessionID: "sess_1"}, -time.Minute)
	if err != nil {
		t.Fatalf("CreateAccessToken expired failed: %v", err)
	}
	if _, err := rotatedTok.ParseAccessToken(expiredStr); !errs.ErrTokenExpired.Is(err) {
		t.Fatalf("expected ErrTokenExpired, got %v", err)
	}
}

func TestGenerateAndHashRefreshToken(t *testing.T) {
	raw1, hash1, err := GenerateRefreshToken()
	if err != nil {
		t.Fatalf("GenerateRefreshToken #1 failed: %v", err)
	}
	raw2, hash2, err := GenerateRefreshToken()
	if err != nil {
		t.Fatalf("GenerateRefreshToken #2 failed: %v", err)
	}
	if !strings.HasPrefix(raw1, "rt_") || len(raw1) < 40 {
		t.Fatalf("unexpected refresh token format: %q", raw1)
	}
	if len(hash1) != 64 || raw1 == raw2 || hash1 == hash2 {
		t.Fatalf("expected distinct 64-hex SHA256 hashes")
	}
	if HashRefreshToken(raw1) != hash1 {
		t.Fatalf("HashRefreshToken deterministic check failed")
	}
}

func TestOnlyIssuedSigningAlgorithmAccepted(t *testing.T) {
	verifier := New(1, "test-signature")
	claims := verifier.buildAccessClaims(AccessClaims{UserID: "u"}, time.Hour)
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS512, claims).SignedString([]byte(verifier.Secret))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.ParseAccessToken(tok); err == nil {
		t.Fatal("accepted alternate signing algorithm")
	}
}
