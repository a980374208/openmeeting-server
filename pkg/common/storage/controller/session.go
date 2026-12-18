package controller

import (
	"context"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/cache"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/database"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/tools/errs"
)

type Session interface {
	Create(ctx context.Context, session *model.UserSession, cacheTTL time.Duration) error
	TakeBySessionID(ctx context.Context, sessionID string) (*model.UserSession, error)
	TakeByRefreshHash(ctx context.Context, rtHash string) (*model.UserSession, error)
	TakeByPrevRefreshHash(ctx context.Context, prevRtHash string) (*model.UserSession, error)
	ListActiveByUserID(ctx context.Context, userID string) ([]*model.UserSession, error)
	ListActiveByUserAndGroup(ctx context.Context, userID, platformGroup string) ([]*model.UserSession, error)
	CASRotateRefresh(ctx context.Context, sessionID string, expectedVersion int64, expectedCurHash string, newHash string, rotatedAtMs int64, graceUntilMs int64, newExpiresAtMs int64, newExpireAt time.Time, newAccessJTI string, unackedRotations int32, userAuthEpoch int64, clientIP string, cacheTTL time.Duration, prevVerGraceMs int64) (*model.UserSession, error)
	MarkCurrentVerAcked(ctx context.Context, sessionID string, tokenVersion int64, entry *cache.SessionCacheEntry, cacheTTL time.Duration) error
	RevokeBySessionIDs(ctx context.Context, userID string, sessionIDs []string, reason string, revokedAtMs int64, expireAt time.Time, tombstoneTTL time.Duration) error
	RevokeAllByUserID(ctx context.Context, userID string, reason string, revokedAtMs int64, expireAt time.Time, tombstoneTTL time.Duration) ([]*model.UserSession, error)
	SyncSessionCache(ctx context.Context, sess *model.UserSession, ttl time.Duration, prevVerGraceUntilMs int64) error
	SyncUserEpochCache(ctx context.Context, userID string, authEpoch int64, status int32, ttl time.Duration) error
	SaveRefreshGrace(ctx context.Context, prevRtHash string, payload *cache.RefreshGracePayload, ttl time.Duration) error
	LoadRefreshGrace(ctx context.Context, prevRtHash string) (*cache.RefreshGracePayload, error)
	DeleteRefreshGrace(ctx context.Context, prevRtHash string) error
	AcquireRefreshLock(ctx context.Context, sessionID, lockToken string, ttl time.Duration) (bool, error)
	ReleaseRefreshLock(ctx context.Context, sessionID, lockToken string) error
}

type SessionStorageManager struct {
	db    database.Session
	cache cache.Session
}

func NewSession(db database.Session, c cache.Session) Session {
	return &SessionStorageManager{db: db, cache: c}
}

func toSessionCacheEntry(s *model.UserSession, prevVerGraceUntilMs int64) *cache.SessionCacheEntry {
	if s == nil {
		return nil
	}
	return &cache.SessionCacheEntry{
		UserID:              s.UserID,
		DeviceID:            s.DeviceID,
		Platform:            s.Platform,
		PlatformGroup:       s.PlatformGroup,
		LegacySingleToken:   s.LegacySingleToken,
		TokenVersion:        s.TokenVersion,
		CurrentVerAcked:     s.CurrentVerAcked,
		AuthEpoch:           s.UserAuthEpoch,
		Status:              s.Status,
		RevokedReason:       s.RevokedReason,
		PrevVerGraceUntilMs: prevVerGraceUntilMs,
		ExpiresAtMs:         s.ExpiresAtMs,
	}
}

func (m *SessionStorageManager) Create(ctx context.Context, session *model.UserSession, cacheTTL time.Duration) error {
	if err := m.db.Create(ctx, session); err != nil {
		return err
	}
	if m.cache != nil {
		_ = m.cache.SetSessionCache(ctx, session.SessionID, toSessionCacheEntry(session, 0), cacheTTL)
	}
	return nil
}

func (m *SessionStorageManager) TakeBySessionID(ctx context.Context, sessionID string) (*model.UserSession, error) {
	return m.db.TakeBySessionID(ctx, sessionID)
}

func (m *SessionStorageManager) TakeByRefreshHash(ctx context.Context, rtHash string) (*model.UserSession, error) {
	return m.db.TakeByRefreshHash(ctx, rtHash)
}

func (m *SessionStorageManager) TakeByPrevRefreshHash(ctx context.Context, prevRtHash string) (*model.UserSession, error) {
	return m.db.TakeByPrevRefreshHash(ctx, prevRtHash)
}

func (m *SessionStorageManager) ListActiveByUserID(ctx context.Context, userID string) ([]*model.UserSession, error) {
	return m.db.ListActiveByUserID(ctx, userID)
}

func (m *SessionStorageManager) ListActiveByUserAndGroup(ctx context.Context, userID, platformGroup string) ([]*model.UserSession, error) {
	return m.db.ListActiveByUserAndGroup(ctx, userID, platformGroup)
}

func (m *SessionStorageManager) CASRotateRefresh(
	ctx context.Context,
	sessionID string,
	expectedVersion int64,
	expectedCurHash string,
	newHash string,
	rotatedAtMs int64,
	graceUntilMs int64,
	newExpiresAtMs int64,
	newExpireAt time.Time,
	newAccessJTI string,
	unackedRotations int32,
	userAuthEpoch int64,
	clientIP string,
	cacheTTL time.Duration,
	prevVerGraceMs int64,
) (*model.UserSession, error) {
	updated, err := m.db.CASRotateRefresh(
		ctx, sessionID, expectedVersion, expectedCurHash, newHash,
		rotatedAtMs, graceUntilMs, newExpiresAtMs, newExpireAt,
		newAccessJTI, unackedRotations, userAuthEpoch, clientIP,
	)
	if err != nil {
		return nil, err
	}
	if m.cache != nil {
		_ = m.cache.SetSessionCache(ctx, updated.SessionID, toSessionCacheEntry(updated, rotatedAtMs+prevVerGraceMs), cacheTTL)
	}
	return updated, nil
}

func (m *SessionStorageManager) MarkCurrentVerAcked(ctx context.Context, sessionID string, tokenVersion int64, entry *cache.SessionCacheEntry, cacheTTL time.Duration) error {
	if err := m.db.MarkCurrentVerAcked(ctx, sessionID, tokenVersion); err != nil {
		return err
	}
	if m.cache != nil && entry != nil {
		cp := *entry
		cp.CurrentVerAcked = true
		_ = m.cache.SetSessionCache(ctx, sessionID, &cp, cacheTTL)
	}
	return nil
}

func (m *SessionStorageManager) RevokeBySessionIDs(ctx context.Context, userID string, sessionIDs []string, reason string, revokedAtMs int64, expireAt time.Time, tombstoneTTL time.Duration) error {
	if len(sessionIDs) == 0 {
		return nil
	}
	if err := m.db.RevokeBySessionIDs(ctx, sessionIDs, reason, revokedAtMs, expireAt); err != nil {
		return err
	}
	if m.cache != nil {
		for _, sid := range sessionIDs {
			_ = m.cache.SetSessionCache(ctx, sid, &cache.SessionCacheEntry{
				UserID:        userID,
				Status:        model.SessionStatusRevoked,
				RevokedReason: reason,
			}, tombstoneTTL)
		}
	}
	return nil
}

func (m *SessionStorageManager) RevokeAllByUserID(ctx context.Context, userID string, reason string, revokedAtMs int64, expireAt time.Time, tombstoneTTL time.Duration) ([]*model.UserSession, error) {
	revoked, err := m.db.RevokeAllByUserID(ctx, userID, reason, revokedAtMs, expireAt)
	if err != nil {
		return nil, err
	}
	if m.cache != nil {
		for _, sess := range revoked {
			_ = m.cache.SetSessionCache(ctx, sess.SessionID, &cache.SessionCacheEntry{
				UserID:        sess.UserID,
				DeviceID:      sess.DeviceID,
				Platform:      sess.Platform,
				PlatformGroup: sess.PlatformGroup,
				TokenVersion:  sess.TokenVersion,
				AuthEpoch:     sess.UserAuthEpoch,
				Status:        model.SessionStatusRevoked,
				RevokedReason: reason,
			}, tombstoneTTL)
		}
	}
	return revoked, nil
}

func (m *SessionStorageManager) SyncSessionCache(ctx context.Context, sess *model.UserSession, ttl time.Duration, prevVerGraceUntilMs int64) error {
	if m.cache == nil || sess == nil {
		return nil
	}
	return m.cache.SetSessionCache(ctx, sess.SessionID, toSessionCacheEntry(sess, prevVerGraceUntilMs), ttl)
}

func (m *SessionStorageManager) SyncUserEpochCache(ctx context.Context, userID string, authEpoch int64, status int32, ttl time.Duration) error {
	if m.cache == nil || userID == "" {
		return nil
	}
	return m.cache.SetUserEpochCache(ctx, userID, &cache.UserEpochEntry{
		AuthEpoch: authEpoch,
		Status:    status,
	}, ttl)
}

func (m *SessionStorageManager) SaveRefreshGrace(ctx context.Context, prevRtHash string, payload *cache.RefreshGracePayload, ttl time.Duration) error {
	if m.cache == nil {
		return nil
	}
	return m.cache.SaveRefreshGrace(ctx, prevRtHash, payload, ttl)
}

func (m *SessionStorageManager) LoadRefreshGrace(ctx context.Context, prevRtHash string) (*cache.RefreshGracePayload, error) {
	if m.cache == nil {
		return nil, nil
	}
	return m.cache.LoadRefreshGrace(ctx, prevRtHash)
}

func (m *SessionStorageManager) DeleteRefreshGrace(ctx context.Context, prevRtHash string) error {
	if m.cache == nil {
		return nil
	}
	return m.cache.DeleteRefreshGrace(ctx, prevRtHash)
}

func (m *SessionStorageManager) AcquireRefreshLock(ctx context.Context, sessionID, lockToken string, ttl time.Duration) (bool, error) {
	if m.cache == nil {
		return true, nil
	}
	return m.cache.AcquireRefreshLock(ctx, sessionID, lockToken, ttl)
}

func (m *SessionStorageManager) ReleaseRefreshLock(ctx context.Context, sessionID, lockToken string) error {
	if m.cache == nil {
		return nil
	}
	return m.cache.ReleaseRefreshLock(ctx, sessionID, lockToken)
}

// MapRevokeReasonErr maps a persisted session revocation reason to the client-facing API/RPC error.
func MapRevokeReasonErr(reason string) error {
	switch reason {
	case model.RevokeReasonDuplicatedLogin:
		return servererrs.ErrKickOffMeeting.WrapMsg("kick off meeting for login duplicated, please login again")
	case model.RevokeReasonAccountDisabled:
		return servererrs.ErrAccountDisabled.WrapMsg("account is disabled")
	case model.RevokeReasonPasswordChanged:
		return servererrs.ErrPasswordChanged.WrapMsg("password changed, please login again")
	case model.RevokeReasonReuseDetected:
		return servererrs.ErrRefreshTokenReuse.WrapMsg("session revoked for token reuse")
	case model.RevokeReasonLogout, model.RevokeReasonTokenRevoked, model.RevokeReasonAdminKick:
		return servererrs.ErrSessionRevoked.WrapMsg("session revoked, please login again")
	default:
		return errs.ErrTokenInvalid.WrapMsg("session invalid")
	}
}
