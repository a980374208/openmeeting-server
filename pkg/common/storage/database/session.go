package database

import (
	"context"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
)

type Session interface {
	Create(ctx context.Context, session *model.UserSession) error
	TakeBySessionID(ctx context.Context, sessionID string) (*model.UserSession, error)
	TakeByRefreshHash(ctx context.Context, rtHash string) (*model.UserSession, error)
	TakeByPrevRefreshHash(ctx context.Context, prevRtHash string) (*model.UserSession, error)
	ListActiveByUserID(ctx context.Context, userID string) ([]*model.UserSession, error)
	ListActiveByUserAndGroup(ctx context.Context, userID, platformGroup string) ([]*model.UserSession, error)
	// CASRotateRefresh atomically rotates refresh_token_hash / token_version when current_ver matches.
	CASRotateRefresh(ctx context.Context, sessionID string, expectedVersion int64, expectedCurHash string, newHash string, rotatedAtMs int64, graceUntilMs int64, newExpiresAtMs int64, newExpireAt time.Time, newAccessJTI string, unackedRotations int32, userAuthEpoch int64, clientIP string) (*model.UserSession, error)
	MarkCurrentVerAcked(ctx context.Context, sessionID string, tokenVersion int64) error
	RevokeBySessionIDs(ctx context.Context, sessionIDs []string, reason string, revokedAtMs int64, expireAt time.Time) error
	RevokeAllByUserID(ctx context.Context, userID string, reason string, revokedAtMs int64, expireAt time.Time) ([]*model.UserSession, error)
}
