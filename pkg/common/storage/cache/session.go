package cache

import (
	"context"
	"time"
)

type SessionCacheEntry struct {
	UserID              string `json:"uid"`
	DeviceID            string `json:"did"`
	Platform            string `json:"plat"`
	PlatformGroup       string `json:"pg"`
	LegacySingleToken   bool   `json:"legacySingleToken,omitempty"`
	TokenVersion        int64  `json:"ver"`
	CurrentVerAcked     bool   `json:"acked"`
	AuthEpoch           int64  `json:"ep"`
	Status              string `json:"status"`
	RevokedReason       string `json:"reason,omitempty"`
	PrevVerGraceUntilMs int64  `json:"prevVerGraceUntilMs,omitempty"`
	ExpiresAtMs         int64  `json:"expMs"`
}

type UserEpochEntry struct {
	AuthEpoch int64 `json:"ep"`
	Status    int32 `json:"status"`
}

type RefreshGracePayload struct {
	AccessToken             string `json:"accessToken"`
	RefreshToken            string `json:"refreshToken"`
	SessionID               string `json:"sessionID"`
	TokenVersion            int64  `json:"tokenVersion"`
	AccessTokenExpiresAtMs  int64  `json:"accessTokenExpiresAtMs"`
	RefreshTokenExpiresAtMs int64  `json:"refreshTokenExpiresAtMs"`
	ServerTimeMs            int64  `json:"serverTimeMs"`
}

type Session interface {
	SetSessionCache(ctx context.Context, sessionID string, entry *SessionCacheEntry, ttl time.Duration) error
	SetUserEpochCache(ctx context.Context, userID string, entry *UserEpochEntry, ttl time.Duration) error
	SaveRefreshGrace(ctx context.Context, prevRtHash string, payload *RefreshGracePayload, ttl time.Duration) error
	LoadRefreshGrace(ctx context.Context, prevRtHash string) (*RefreshGracePayload, error)
	DeleteRefreshGrace(ctx context.Context, prevRtHash string) error
	AcquireRefreshLock(ctx context.Context, sessionID, lockToken string, ttl time.Duration) (bool, error)
	ReleaseRefreshLock(ctx context.Context, sessionID, lockToken string) error
}
