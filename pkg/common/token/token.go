package token

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v4"
	"github.com/google/uuid"
	"github.com/openimsdk/tools/errs"
)

type AccessClaims struct {
	UserID        string `json:"UserID"`
	SessionID     string `json:"sid,omitempty"`
	DeviceID      string `json:"did,omitempty"`
	Platform      string `json:"plat,omitempty"`
	PlatformGroup string `json:"pg,omitempty"`
	TokenVersion  int64  `json:"ver,omitempty"`
	AuthEpoch     int64  `json:"ep,omitempty"`
	TokenType     string `json:"typ,omitempty"`
	jwt.RegisteredClaims
}

type TokenOptions struct {
	Secret          string
	PreviousSecrets []string
	Expires         time.Duration
}

type Token struct {
	Expires         time.Duration
	Secret          string
	PreviousSecrets []string
}

func New(expire int, secret string) *Token {
	if expire <= 0 {
		expire = 1
	}
	return &Token{
		Expires: time.Duration(expire) * time.Hour * 24,
		Secret:  secret,
	}
}

func NewWithOptions(opts TokenOptions) *Token {
	exp := opts.Expires
	if exp <= 0 {
		exp = 2 * time.Hour
	}
	prev := make([]string, 0, len(opts.PreviousSecrets))
	for _, s := range opts.PreviousSecrets {
		if s != "" && s != opts.Secret {
			prev = append(prev, s)
		}
	}
	return &Token{
		Expires:         exp,
		Secret:          opts.Secret,
		PreviousSecrets: prev,
	}
}

func (t *Token) secretKey(secret string) jwt.Keyfunc {
	return func(_ *jwt.Token) (any, error) {
		return []byte(secret), nil
	}
}

func (t *Token) buildAccessClaims(in AccessClaims, ttl time.Duration) AccessClaims {
	if ttl == 0 {
		ttl = t.Expires
		if ttl <= 0 {
			ttl = 24 * time.Hour
		}
	}
	now := time.Now()
	if in.TokenType == "" && in.SessionID != "" {
		in.TokenType = "access"
	}
	in.RegisteredClaims = jwt.RegisteredClaims{
		ID:        uuid.NewString(),
		ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		IssuedAt:  jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now.Add(-time.Minute)),
	}
	return in
}

func (t *Token) parseWithSecret(str, secret string) (*AccessClaims, error) {
	parsed, err := jwt.ParseWithClaims(str, &AccessClaims{}, t.secretKey(secret), jwt.WithValidMethods([]string{"HS256"}))
	if err != nil {
		var ve *jwt.ValidationError
		if errors.As(err, &ve) {
			if ve.Errors&jwt.ValidationErrorMalformed != 0 {
				return nil, errs.ErrTokenMalformed.Wrap()
			} else if ve.Errors&jwt.ValidationErrorExpired != 0 {
				return nil, errs.ErrTokenExpired.Wrap()
			} else if ve.Errors&jwt.ValidationErrorNotValidYet != 0 {
				return nil, errs.ErrTokenNotValidYet.Wrap()
			} else if ve.Errors&jwt.ValidationErrorSignatureInvalid != 0 {
				return nil, errs.ErrTokenInvalid.Wrap()
			}
			return nil, errs.ErrTokenUnknown.Wrap()
		}
		return nil, errs.ErrTokenNotValidYet.Wrap()
	}
	c, ok := parsed.Claims.(*AccessClaims)
	if ok && parsed.Valid && strings.TrimSpace(c.UserID) != "" {
		return c, nil
	}
	return nil, errs.ErrTokenNotValidYet.Wrap()
}

func (t *Token) ParseAccessToken(str string) (*AccessClaims, error) {
	c, err := t.parseWithSecret(str, t.Secret)
	if err == nil {
		return c, nil
	}
	if errs.ErrTokenInvalid.Is(err) && len(t.PreviousSecrets) > 0 {
		for _, prev := range t.PreviousSecrets {
			c2, err2 := t.parseWithSecret(str, prev)
			if err2 == nil {
				return c2, nil
			}
			if !errs.ErrTokenInvalid.Is(err2) {
				return nil, err2
			}
		}
	}
	return nil, err
}

func (t *Token) CreateAccessTokenWithJTI(in AccessClaims, ttl time.Duration) (string, string, int64, error) {
	claims := t.buildAccessClaims(in, ttl)
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	str, err := tok.SignedString([]byte(t.Secret))
	if err != nil {
		return "", "", 0, errs.Wrap(err)
	}
	expMs := claims.ExpiresAt.Time.UnixMilli()
	return str, claims.ID, expMs, nil
}

func (t *Token) CreateAccessToken(in AccessClaims, ttl time.Duration) (string, int64, error) {
	str, _, expMs, err := t.CreateAccessTokenWithJTI(in, ttl)
	return str, expMs, err
}

func (t *Token) CreateToken(UserID string) (string, error) {
	str, _, err := t.CreateAccessToken(AccessClaims{UserID: UserID}, t.Expires)
	return str, err
}

func (t *Token) GetToken(token string) (string, error) {
	c, err := t.ParseAccessToken(token)
	if err != nil {
		return "", err
	}
	return c.UserID, nil
}

// GenerateRefreshToken produces a 256-bit cryptographically random opaque token
// prefixed with "rt_" and returns both the raw token and its SHA-256 hex digest.
func GenerateRefreshToken() (raw string, hashHex string, err error) {
	var buf [32]byte
	if _, err = rand.Read(buf[:]); err != nil {
		return "", "", errs.WrapMsg(err, "generate refresh token entropy failed")
	}
	raw = "rt_" + base64.RawURLEncoding.EncodeToString(buf[:])
	return raw, HashRefreshToken(raw), nil
}

// HashRefreshToken computes the lowercase SHA-256 hex digest of a raw refresh token.
func HashRefreshToken(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:])
}
