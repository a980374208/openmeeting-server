package user

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/openmeeting-server/pkg/common/constant"
	"github.com/openimsdk/openmeeting-server/pkg/common/securetools"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/cache"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/controller"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/common/token"
	"github.com/openimsdk/openmeeting-server/pkg/sessionrpc"
	pbmeeting "github.com/openimsdk/protocol/openmeeting/meeting"
	"github.com/openimsdk/tools/errs"
	"github.com/openimsdk/tools/log"
	"google.golang.org/grpc/metadata"
)

const (
	MetaSessionID        = "cohavora-session-id"
	MetaDeviceID         = "cohavora-device-id"
	MetaPlatform         = "cohavora-platform"
	MetaTargetSessionIDs = "cohavora-target-session-ids"
	MetaTargetDeviceIDs  = "cohavora-target-device-ids"
)

func (s *userServer) effectiveTokenConfig() config.TokenConfig {
	if s != nil && s.config != nil {
		return s.config.Rpc.EffectiveToken()
	}
	return (config.TokenConfig{}).Normalized("", 1)
}

func (s *userServer) accessTTL() time.Duration {
	return time.Duration(s.effectiveTokenConfig().AccessExpireSeconds) * time.Second
}

func (s *userServer) legacyAccessTTL() time.Duration {
	return time.Duration(s.effectiveTokenConfig().LegacyAccessExpireSeconds) * time.Second
}

func (s *userServer) refreshTTL() time.Duration {
	return time.Duration(s.effectiveTokenConfig().RefreshExpireDays) * 24 * time.Hour
}

func (s *userServer) maxSessionLifetime() time.Duration {
	return time.Duration(s.effectiveTokenConfig().MaxSessionLifetimeDays) * 24 * time.Hour
}

func (s *userServer) refreshGraceDuration() time.Duration {
	return time.Duration(s.effectiveTokenConfig().RefreshGraceSeconds) * time.Second
}

func (s *userServer) accessVersionGraceMs() int64 {
	return int64(s.effectiveTokenConfig().AccessVersionGraceSeconds) * 1000
}

func (s *userServer) sessionCacheTTL(sess *model.UserSession) time.Duration {
	minTTL := s.accessTTL() + 10*time.Minute
	if minTTL < 24*time.Hour {
		minTTL = 24 * time.Hour
	}
	if sess == nil || sess.ExpiresAtMs <= 0 {
		return minTTL
	}
	rem := time.Until(time.UnixMilli(sess.ExpiresAtMs))
	if rem <= 0 {
		return time.Minute
	}
	if rem < minTTL {
		return rem
	}
	return minTTL
}

func (s *userServer) tombstoneTTL() time.Duration {
	return s.accessTTL() + 10*time.Minute
}

func (s *userServer) maxActiveForGroup(group string) int {
	cfg := s.effectiveTokenConfig()
	if group == model.PlatformGroupLegacy {
		return 1
	}
	if v, ok := cfg.MaxActiveSessions[group]; ok && v > 0 {
		return v
	}
	if group == model.PlatformGroupWeb {
		return 2
	}
	return 1
}

func sessionsToDTOsWithOnline(sessions []*model.UserSession, currentSessionID string, onlineIDs map[string]struct{}, assumedOnlineSessionID string) []sessionrpc.SessionDTO {
	out := make([]sessionrpc.SessionDTO, 0, len(sessions))
	for _, sess := range sessions {
		if sess == nil {
			continue
		}
		isCurrent := currentSessionID != "" && sess.SessionID == currentSessionID
		_, wsOnline := onlineIDs[sess.SessionID]
		isOnline := isCurrent || (assumedOnlineSessionID != "" && sess.SessionID == assumedOnlineSessionID) || wsOnline
		// Hide offline non-current legacy/script tokens from signed-in device lists.
		if (sess.PlatformGroup == model.PlatformGroupLegacy || sess.LegacySingleToken) && !isCurrent && !isOnline {
			continue
		}
		out = append(out, sessionrpc.SessionDTO{
			SessionID:      sess.SessionID,
			DeviceID:       sess.DeviceID,
			DeviceName:     sess.DeviceName,
			AppVersion:     sess.AppVersion,
			Platform:       sess.Platform,
			PlatformGroup:  sess.PlatformGroup,
			CreatedAtMs:    sess.CreatedAtMs,
			LastActiveAtMs: sess.LastActiveAtMs,
			IsCurrent:      isCurrent,
			Online:         isOnline,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IsCurrent != out[j].IsCurrent {
			return out[i].IsCurrent
		}
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		return out[i].LastActiveAtMs > out[j].LastActiveAtMs
	})
	return out
}

func (s *userServer) buildSessionDTOs(ctx context.Context, userID string, sessions []*model.UserSession, currentSessionID, assumedOnlineSessionID string) []sessionrpc.SessionDTO {
	var onlineIDs map[string]struct{}
	if s.eventHub != nil && userID != "" {
		if ids, err := s.eventHub.GetOnlineSessionIDs(ctx, userID); err == nil {
			onlineIDs = ids
		}
	}
	return sessionsToDTOsWithOnline(sessions, currentSessionID, onlineIDs, assumedOnlineSessionID)
}

func appendCSVHeader(ctx context.Context, kv ...string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, kv...)
}

func extractMetadataValue(ctx context.Context, key string) string {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ""
	}
	vals := md.Get(strings.ToLower(key))
	if len(vals) == 0 {
		return ""
	}
	return strings.TrimSpace(vals[0])
}

func (s *userServer) cleanMeetingTargets(ctx context.Context, userID, reason string, reasonCode pbmeeting.KickOffReason, sessionIDs, deviceIDs []string) {
	if s.meetingRpc == nil || s.meetingRpc.Client == nil || userID == "" {
		return
	}
	outCtx := ctx
	if len(sessionIDs) > 0 || len(deviceIDs) > 0 {
		var kvs []string
		if len(sessionIDs) > 0 {
			kvs = append(kvs, MetaTargetSessionIDs, strings.Join(sessionIDs, ","))
		}
		if len(deviceIDs) > 0 {
			kvs = append(kvs, MetaTargetDeviceIDs, strings.Join(deviceIDs, ","))
		}
		outCtx = appendCSVHeader(ctx, kvs...)
	}
	_, err := s.meetingRpc.Client.CleanPreviousMeetings(outCtx, &pbmeeting.CleanPreviousMeetingsReq{
		UserID:     userID,
		Reason:     reason,
		ReasonCode: int32(reasonCode),
	})
	if err != nil {
		log.ZWarn(ctx, "clean meeting targets failed", err, "userID", userID, "reason", reason)
	}
}

func (s *userServer) publishDevicesChanged(ctx context.Context, userID, trigger, changedPlatform, changedDeviceName string) {
	s.publishDevicesChangedWithOnline(ctx, userID, trigger, changedPlatform, changedDeviceName, "")
}

func (s *userServer) publishDevicesChangedWithOnline(ctx context.Context, userID, trigger, changedPlatform, changedDeviceName, assumedOnlineSessionID string) {
	if s.eventHub == nil || s.sessionStore == nil || userID == "" {
		return
	}
	active, err := s.sessionStore.ListActiveByUserID(ctx, userID)
	if err != nil {
		return
	}
	_ = s.eventHub.PublishSessionDevicesChanged(ctx, userID, map[string]any{
		"activeSessions":    s.buildSessionDTOs(ctx, userID, active, "", assumedOnlineSessionID),
		"trigger":           trigger,
		"changedPlatform":   changedPlatform,
		"changedDeviceName": changedDeviceName,
	})
}

func (s *userServer) revokeSessionSliceAndNotify(
	ctx context.Context,
	userID string,
	targets []*model.UserSession,
	reason string,
	keepSessionID string,
	meetingReason string,
	meetingReasonCode pbmeeting.KickOffReason,
) error {
	if len(targets) == 0 {
		return nil
	}
	nowMs := time.Now().UnixMilli()
	expAt := time.Now()
	sessionIDs := make([]string, 0, len(targets))
	deviceIDSet := make(map[string]struct{}, len(targets))
	deviceIDs := make([]string, 0, len(targets))
	for _, t := range targets {
		if t == nil || t.SessionID == "" {
			continue
		}
		sessionIDs = append(sessionIDs, t.SessionID)
		if t.DeviceID != "" {
			if _, ok := deviceIDSet[t.DeviceID]; !ok {
				deviceIDSet[t.DeviceID] = struct{}{}
				deviceIDs = append(deviceIDs, t.DeviceID)
			}
		}
		if t.PrevRefreshTokenHash != "" && s.sessionStore != nil {
			_ = s.sessionStore.DeleteRefreshGrace(ctx, t.PrevRefreshTokenHash)
		}
	}
	if len(sessionIDs) == 0 {
		return nil
	}
	if s.sessionStore != nil {
		if err := s.sessionStore.RevokeBySessionIDs(ctx, userID, sessionIDs, reason, nowMs, expAt, s.tombstoneTTL()); err != nil {
			return err
		}
	}
	if s.eventHub != nil {
		_ = s.eventHub.PublishSessionKickedTargets(ctx, userID, reason, keepSessionID, sessionIDs)
	}
	s.cleanMeetingTargets(ctx, userID, meetingReason, meetingReasonCode, sessionIDs, deviceIDs)
	return nil
}

func (s *userServer) revokeAllUserSessionsAndNotify(
	ctx context.Context,
	userID string,
	account string,
	reason string,
	bumpEpoch bool,
) int {
	if s.userStorageHandler != nil && bumpEpoch {
		epoch, err := s.userStorageHandler.IncrementAuthEpoch(ctx, userID, account)
		if err == nil && s.sessionStore != nil {
			status := model.UserStatusActive
			if reason == model.RevokeReasonAccountDisabled {
				status = model.UserStatusDisabled
			}
			_ = s.sessionStore.SyncUserEpochCache(ctx, userID, epoch, status, 24*time.Hour)
		}
	}
	if s.userStorageHandler != nil {
		_ = s.userStorageHandler.ClearUserToken(ctx, userID)
	}

	kicked := 0
	if s.sessionStore != nil {
		revoked, err := s.sessionStore.RevokeAllByUserID(ctx, userID, reason, time.Now().UnixMilli(), time.Now(), s.tombstoneTTL())
		if err == nil {
			kicked = len(revoked)
			for _, r := range revoked {
				if r.PrevRefreshTokenHash != "" {
					_ = s.sessionStore.DeleteRefreshGrace(ctx, r.PrevRefreshTokenHash)
				}
			}
		}
	}
	if s.eventHub != nil {
		_ = s.eventHub.PublishSessionKickedTargets(ctx, userID, reason, "", nil)
	}
	s.cleanMeetingTargets(ctx, userID, constant.KickOffLogout, pbmeeting.KickOffReason_Logout, nil, nil)
	return kicked
}

func (s *userServer) LoginWithSession(ctx context.Context, req *sessionrpc.LoginWithSessionReq) (*sessionrpc.LoginWithSessionResp, error) {
	if req == nil || strings.TrimSpace(req.Account) == "" || req.Password == "" {
		return nil, errs.ErrArgs.WrapMsg("account and password are required")
	}
	user, err := s.userStorageHandler.GetByAccount(ctx, strings.TrimSpace(req.Account))
	if err != nil {
		return nil, servererrs.ErrUserPasswordError.WrapMsg("wrong password or user account")
	}
	if user.Status == model.UserStatusDisabled {
		return nil, servererrs.ErrAccountDisabled.WrapMsg("account is disabled")
	}
	if !securetools.CheckPassword(req.Password, user.Password, user.SaltValue) {
		return nil, servererrs.ErrUserPasswordError.WrapMsg("wrong password or user account")
	}
	if securetools.IsLegacyHash(user.Password) && len(req.Password) <= 72 {
		newHash, err := securetools.HashPassword(req.Password)
		if err != nil {
			return nil, err
		}
		if uErr := s.userStorageHandler.UpdateProfile(ctx, user.UserID, user.Account, map[string]any{
			"password":   newHash,
			"salt_value": "",
		}); uErr != nil {
			log.ZWarn(ctx, "silent legacy password upgrade failed", uErr, "userID", user.UserID)
		}
	}

	deviceID := strings.TrimSpace(req.DeviceID)
	isLegacyClient := deviceID == ""
	platform, platformGroup := model.NormalizePlatformAndGroup(req.Platform)
	if isLegacyClient {
		// Preserve explicit desktop/mobile/web platform grouping so clients missing
		// deviceID still obey same-group mutual exclusion.
		if platformGroup == model.PlatformGroupLegacy {
			platform = model.PlatformLegacy
		}
		deviceID = "legacy_" + uuid.NewString()[:8]
	}

	now := time.Now()
	nowMs := now.UnixMilli()
	accessTTL := s.accessTTL()
	if isLegacyClient {
		accessTTL = s.legacyAccessTTL()
	}

	sessionID := "sess_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	var rawRT, rtHash string
	var rtExpiresAtMs, maxExpiresAtMs int64
	if !isLegacyClient {
		rawRT, rtHash, err = token.GenerateRefreshToken()
		if err != nil {
			return nil, err
		}
		rtExpiresAtMs = now.Add(s.refreshTTL()).UnixMilli()
		maxExpiresAtMs = now.Add(s.maxSessionLifetime()).UnixMilli()
	} else {
		rtExpiresAtMs = now.Add(accessTTL).UnixMilli()
		maxExpiresAtMs = rtExpiresAtMs
	}

	claims := token.AccessClaims{
		UserID:        user.UserID,
		SessionID:     sessionID,
		DeviceID:      deviceID,
		Platform:      platform,
		PlatformGroup: platformGroup,
		TokenVersion:  1,
		AuthEpoch:     user.AuthEpoch,
		TokenType:     "access",
	}
	accessTok, jti, accessExpMs, err := s.tokenVerify.CreateAccessTokenWithJTI(claims, accessTTL)
	if err != nil {
		return nil, err
	}

	// Enforce mutual-exclusion within same platform_group and same device_id before inserting.
	var toKick []*model.UserSession
	if s.sessionStore != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		unlock, err := s.acquireSessionLock(ctx, "login:"+user.UserID+":"+platformGroup)
		if err != nil {
			return nil, err
		}
		defer unlock()
		groupSessions, err := s.sessionStore.ListActiveByUserAndGroup(ctx, user.UserID, platformGroup)
		if err != nil {
			return nil, err
		}
		remaining := make([]*model.UserSession, 0, len(groupSessions))
		for _, gs := range groupSessions {
			if !isLegacyClient && gs.DeviceID == deviceID {
				toKick = append(toKick, gs)
			} else {
				remaining = append(remaining, gs)
			}
		}
		quota := s.maxActiveForGroup(platformGroup)
		if quota <= 0 {
			quota = 1
		}
		for len(remaining) >= quota {
			toKick = append(toKick, remaining[0])
			remaining = remaining[1:]
		}
	}

	newSess := &model.UserSession{
		SessionID:         sessionID,
		UserID:            user.UserID,
		DeviceID:          deviceID,
		DeviceName:        strings.TrimSpace(req.DeviceName),
		AppVersion:        strings.TrimSpace(req.AppVersion),
		Platform:          platform,
		PlatformGroup:     platformGroup,
		RefreshTokenHash:  rtHash,
		TokenVersion:      1,
		CurrentVerAcked:   true,
		UserAuthEpoch:     user.AuthEpoch,
		AccessJTI:         jti,
		LegacySingleToken: isLegacyClient,
		Status:            model.SessionStatusActive,
		CreatedAtMs:       nowMs,
		LastActiveAtMs:    nowMs,
		LastIP:            strings.TrimSpace(req.ClientIP),
		MaxExpiresAtMs:    maxExpiresAtMs,
		ExpiresAtMs:       rtExpiresAtMs,
		ExpireAt:          time.UnixMilli(rtExpiresAtMs),
	}

	if s.sessionStore != nil {
		if err := s.sessionStore.Create(ctx, newSess, s.sessionCacheTTL(newSess)); err != nil {
			return nil, err
		}
		_ = s.sessionStore.SyncUserEpochCache(ctx, user.UserID, user.AuthEpoch, user.Status, 24*time.Hour)
	}
	// Revoke superseded same-group sessions cleanly and keep cross-platform sessions intact.
	if len(toKick) > 0 {
		if err := s.revokeSessionSliceAndNotify(
			ctx, user.UserID, toKick,
			model.RevokeReasonDuplicatedLogin,
			sessionID,
			constant.KickOffDuplicatedLogin,
			pbmeeting.KickOffReason_DuplicatedLogin,
		); err != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			cleanupErr := s.sessionStore.RevokeBySessionIDs(cleanupCtx, user.UserID, []string{sessionID}, model.RevokeReasonTokenRevoked, nowMs, time.Now(), s.tombstoneTTL())
			return nil, errors.Join(err, cleanupErr)
		}
	}
	if isLegacyClient {
		if err := s.userStorageHandler.StoreTokenWithTTL(ctx, user.UserID, accessTok, accessTTL); err != nil {
			return nil, err
		}
	}

	if len(toKick) == 0 && isLegacyClient && s.eventHub != nil {
		_ = s.eventHub.PublishSessionKicked(ctx, user.UserID, model.RevokeReasonDuplicatedLogin, accessTok)
	}

	var activeDTOs []sessionrpc.SessionDTO
	if s.sessionStore != nil {
		if active, aErr := s.sessionStore.ListActiveByUserID(ctx, user.UserID); aErr == nil {
			activeDTOs = s.buildSessionDTOs(ctx, user.UserID, active, sessionID, sessionID)
		}
	}
	if len(activeDTOs) > 1 || len(toKick) > 0 {
		s.publishDevicesChangedWithOnline(ctx, user.UserID, "login", platform, strings.TrimSpace(req.DeviceName), sessionID)
	}

	return &sessionrpc.LoginWithSessionResp{
		UserID:                  user.UserID,
		Token:                   accessTok,
		AccessToken:             accessTok,
		RefreshToken:            rawRT,
		SessionID:               sessionID,
		Nickname:                user.Nickname,
		TokenVersion:            1,
		AccessTokenExpiresAtMs:  accessExpMs,
		RefreshTokenExpiresAtMs: rtExpiresAtMs,
		ServerTimeMs:            nowMs,
		ActiveSessions:          activeDTOs,
	}, nil
}

func (s *userServer) RefreshToken(ctx context.Context, req *sessionrpc.RefreshTokenReq) (*sessionrpc.RefreshTokenResp, error) {
	if req == nil || strings.TrimSpace(req.RefreshToken) == "" || strings.TrimSpace(req.DeviceID) == "" {
		return nil, errs.ErrArgs.WrapMsg("refreshToken and deviceID are required")
	}
	if s.sessionStore == nil {
		return nil, servererrs.ErrInternalServer.WrapMsg("session store unavailable")
	}

	rawRT := strings.TrimSpace(req.RefreshToken)
	rtHash := token.HashRefreshToken(rawRT)
	reqDeviceID := strings.TrimSpace(req.DeviceID)
	reqPlatform, _ := model.NormalizePlatformAndGroup(req.Platform)

	sess, err := s.sessionStore.TakeByRefreshHash(ctx, rtHash)
	if err != nil || sess == nil {
		sess, err = s.sessionStore.TakeByPrevRefreshHash(ctx, rtHash)
		if err != nil || sess == nil {
			return nil, servererrs.ErrRefreshTokenInvalid.WrapMsg("invalid refresh token")
		}
	}
	return s.rotateWithLock(ctx, sess, rtHash, reqDeviceID, reqPlatform, strings.TrimSpace(req.ClientIP))
}

func (s *userServer) revokeReuseDetected(ctx context.Context, sess *model.UserSession) {
	if sess == nil {
		return
	}
	log.ZWarn(ctx, "refresh token reuse attack detected", nil, "userID", sess.UserID, "sessionID", sess.SessionID, "deviceID", sess.DeviceID)
	s.revokeSessionSliceAndNotify(
		ctx, sess.UserID, []*model.UserSession{sess},
		model.RevokeReasonReuseDetected,
		"",
		constant.KickOffLogout,
		pbmeeting.KickOffReason_Logout,
	)
}

func (s *userServer) acquireSessionLock(ctx context.Context, key string) (func(), error) {
	owner := uuid.NewString()
	for i := 0; i <= 10; i++ {
		ok, err := s.sessionStore.AcquireRefreshLock(ctx, key, owner, 30*time.Second)
		if err != nil {
			return nil, err
		}
		if ok {
			return func() { _ = s.sessionStore.ReleaseRefreshLock(context.WithoutCancel(ctx), key, owner) }, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil, servererrs.ErrNetwork.WrapMsg("concurrent session update in progress")
}

func (s *userServer) rotateWithLock(
	ctx context.Context,
	initial *model.UserSession,
	expectedCurHash string,
	reqDeviceID string,
	reqPlatform string,
	clientIP string,
) (*sessionrpc.RefreshTokenResp, error) {
	unlock, err := s.acquireSessionLock(ctx, initial.SessionID)
	if err != nil {
		return nil, err
	}
	defer unlock()

	// Re-fetch authoritative session under lock.
	sess, err := s.sessionStore.TakeBySessionID(ctx, initial.SessionID)
	if err != nil || sess == nil {
		return nil, servererrs.ErrRefreshTokenInvalid.WrapMsg("session not found")
	}
	if sess.Status != model.SessionStatusActive {
		return nil, controller.MapRevokeReasonErr(sess.RevokedReason)
	}
	nowMs := time.Now().UnixMilli()
	if nowMs > sess.ExpiresAtMs {
		return nil, servererrs.ErrRefreshTokenExpired.WrapMsg("refresh token expired")
	}
	if sess.DeviceID != reqDeviceID || sess.Platform != reqPlatform {
		if sess.PrevRefreshTokenHash == expectedCurHash {
			s.revokeReuseDetected(ctx, sess)
			return nil, servererrs.ErrRefreshTokenReuse.WrapMsg("refresh token reuse across devices or platforms")
		}
		return nil, servererrs.ErrRefreshTokenInvalid.WrapMsg("device or platform mismatch")
	}

	users, err := s.userStorageHandler.FindByUserIDs(ctx, []string{sess.UserID})
	if err != nil || len(users) == 0 || users[0] == nil {
		return nil, servererrs.ErrUserAccountNotFoundErr.WrapMsg("user not found")
	}
	user := users[0]
	if user.Status == model.UserStatusDisabled {
		_ = s.sessionStore.SyncUserEpochCache(ctx, user.UserID, user.AuthEpoch, model.UserStatusDisabled, 24*time.Hour)
		s.revokeSessionSliceAndNotify(ctx, user.UserID, []*model.UserSession{sess}, model.RevokeReasonAccountDisabled, "", constant.KickOffLogout, pbmeeting.KickOffReason_Logout)
		return nil, servererrs.ErrAccountDisabled.WrapMsg("account is disabled")
	}
	if sess.UserAuthEpoch != user.AuthEpoch {
		return nil, servererrs.ErrPasswordChanged.WrapMsg("credentials expired due to security update")
	}

	// If another worker already rotated expectedCurHash while we waited for lock, serve grace payload.
	isUnackedRecovery := sess.RefreshTokenHash != expectedCurHash
	if isUnackedRecovery {
		if sess.PrevRefreshTokenHash != expectedCurHash {
			return nil, servererrs.ErrRefreshTokenInvalid.WrapMsg("stale refresh token")
		}
		if nowMs <= sess.GraceUntilMs {
			if grace, gErr := s.sessionStore.LoadRefreshGrace(ctx, expectedCurHash); gErr == nil && grace != nil && grace.SessionID == sess.SessionID && grace.TokenVersion == sess.TokenVersion {
				return &sessionrpc.RefreshTokenResp{
					Token:                   grace.AccessToken,
					AccessToken:             grace.AccessToken,
					RefreshToken:            grace.RefreshToken,
					SessionID:               grace.SessionID,
					TokenVersion:            grace.TokenVersion,
					AccessTokenExpiresAtMs:  grace.AccessTokenExpiresAtMs,
					RefreshTokenExpiresAtMs: grace.RefreshTokenExpiresAtMs,
					ServerTimeMs:            nowMs,
				}, nil
			}
		}
		if sess.CurrentVerAcked || sess.UnackedRotations >= 2 {
			s.revokeReuseDetected(ctx, sess)
			return nil, servererrs.ErrRefreshTokenReuse.WrapMsg("refresh token reuse detected")
		}
	}

	rawNewRT, newRTHash, err := token.GenerateRefreshToken()
	if err != nil {
		return nil, err
	}
	newExpiresAtMs := nowMs + s.refreshTTL().Milliseconds()
	if sess.MaxExpiresAtMs > 0 && newExpiresAtMs > sess.MaxExpiresAtMs {
		newExpiresAtMs = sess.MaxExpiresAtMs
	}
	if newExpiresAtMs <= nowMs {
		return nil, servererrs.ErrRefreshTokenExpired.WrapMsg("session expired")
	}
	accessTTL := s.accessTTL()
	remainingLifetime := time.Duration(newExpiresAtMs-nowMs) * time.Millisecond
	if remainingLifetime < accessTTL {
		accessTTL = remainingLifetime
	}

	newVer := sess.TokenVersion + 1
	accessTok, jti, accessExpMs, err := s.tokenVerify.CreateAccessTokenWithJTI(token.AccessClaims{
		UserID:        user.UserID,
		SessionID:     sess.SessionID,
		DeviceID:      sess.DeviceID,
		Platform:      sess.Platform,
		PlatformGroup: sess.PlatformGroup,
		TokenVersion:  newVer,
		AuthEpoch:     user.AuthEpoch,
		TokenType:     "access",
	}, accessTTL)
	if err != nil {
		return nil, err
	}

	graceDuration := s.refreshGraceDuration()
	graceUntilMs := nowMs + graceDuration.Milliseconds()
	var nextUnacked int32
	if isUnackedRecovery {
		nextUnacked = sess.UnackedRotations + 1
	}

	prevHashForGrace := sess.RefreshTokenHash
	updated, err := s.sessionStore.CASRotateRefresh(
		ctx, sess.SessionID, sess.TokenVersion, sess.RefreshTokenHash, newRTHash,
		nowMs, graceUntilMs, newExpiresAtMs, time.UnixMilli(newExpiresAtMs),
		jti, nextUnacked, user.AuthEpoch, clientIP,
		s.sessionCacheTTL(sess), s.accessVersionGraceMs(),
	)
	if err != nil {
		return nil, errs.WrapMsg(err, "rotate session refresh token failed")
	}

	_ = s.sessionStore.SaveRefreshGrace(ctx, prevHashForGrace, &cache.RefreshGracePayload{
		AccessToken:             accessTok,
		RefreshToken:            rawNewRT,
		SessionID:               updated.SessionID,
		TokenVersion:            updated.TokenVersion,
		AccessTokenExpiresAtMs:  accessExpMs,
		RefreshTokenExpiresAtMs: updated.ExpiresAtMs,
		ServerTimeMs:            nowMs,
	}, graceDuration)

	return &sessionrpc.RefreshTokenResp{
		Token:                   accessTok,
		AccessToken:             accessTok,
		RefreshToken:            rawNewRT,
		SessionID:               updated.SessionID,
		TokenVersion:            updated.TokenVersion,
		AccessTokenExpiresAtMs:  accessExpMs,
		RefreshTokenExpiresAtMs: updated.ExpiresAtMs,
		ServerTimeMs:            nowMs,
	}, nil
}

func (s *userServer) ValidateAccessToken(ctx context.Context, req *sessionrpc.ValidateAccessTokenReq) (*sessionrpc.ValidateAccessTokenResp, error) {
	if req == nil || strings.TrimSpace(req.Token) == "" {
		return nil, errs.ErrArgs.WrapMsg("token is empty")
	}
	claims, err := s.tokenVerify.ParseAccessToken(req.Token)
	if err != nil {
		return nil, err
	}
	users, err := s.userStorageHandler.FindWithError(ctx, []string{claims.UserID})
	if err != nil || len(users) == 0 || users[0] == nil {
		return nil, servererrs.ErrUserAccountNotFoundErr.WrapMsg("user not found")
	}
	u := users[0]
	if s.sessionStore != nil {
		_ = s.sessionStore.SyncUserEpochCache(ctx, u.UserID, u.AuthEpoch, u.Status, 24*time.Hour)
	}
	if u.Status == model.UserStatusDisabled {
		return nil, servererrs.ErrAccountDisabled.WrapMsg("account is disabled")
	}

	// Legacy token (without session_id) fallback path.
	if claims.SessionID == "" {
		if u.AuthEpoch > claims.AuthEpoch {
			return nil, servererrs.ErrPasswordChanged.WrapMsg("credentials expired")
		}
		userToken, gErr := s.userStorageHandler.GetToken(ctx, claims.UserID)
		if gErr != nil {
			return nil, servererrs.ErrUserTokenNotFoundErr.WrapMsg("get user token failed")
		}
		if userToken == constant.KickOffMeetingMsg {
			return nil, servererrs.ErrKickOffMeeting.WrapMsg("kick off meeting, please login again")
		}
		if req.Token != userToken {
			return nil, servererrs.ErrKickOffMeeting.WrapMsg("kick off meeting for login duplicated, please login again")
		}
		return &sessionrpc.ValidateAccessTokenResp{UserID: claims.UserID, AuthEpoch: u.AuthEpoch}, nil
	}

	if s.sessionStore == nil {
		return &sessionrpc.ValidateAccessTokenResp{
			UserID:        claims.UserID,
			SessionID:     claims.SessionID,
			DeviceID:      claims.DeviceID,
			Platform:      claims.Platform,
			PlatformGroup: claims.PlatformGroup,
			TokenVersion:  claims.TokenVersion,
			AuthEpoch:     claims.AuthEpoch,
		}, nil
	}

	sess, err := s.sessionStore.TakeBySessionID(ctx, claims.SessionID)
	if err != nil || sess == nil {
		return nil, errs.ErrTokenInvalid.WrapMsg("session not found")
	}
	if sess.UserID != claims.UserID {
		return nil, errs.ErrTokenInvalid.WrapMsg("session owner mismatch")
	}
	if sess.Status != model.SessionStatusActive {
		_ = s.sessionStore.SyncSessionCache(ctx, sess, s.tombstoneTTL(), 0)
		return nil, controller.MapRevokeReasonErr(sess.RevokedReason)
	}
	if u.AuthEpoch != sess.UserAuthEpoch || claims.AuthEpoch != u.AuthEpoch {
		return nil, servererrs.ErrPasswordChanged.WrapMsg("credentials expired due to password or security change")
	}
	nowMs := time.Now().UnixMilli()
	if nowMs > sess.ExpiresAtMs {
		return nil, servererrs.ErrRefreshTokenExpired.WrapMsg("session expired")
	}

	prevGraceUntil := sess.PrevRotatedAtMs + s.accessVersionGraceMs()
	if claims.TokenVersion == sess.TokenVersion {
		if !sess.CurrentVerAcked {
			_ = s.sessionStore.MarkCurrentVerAcked(ctx, sess.SessionID, sess.TokenVersion, &cache.SessionCacheEntry{
				UserID:              sess.UserID,
				DeviceID:            sess.DeviceID,
				Platform:            sess.Platform,
				PlatformGroup:       sess.PlatformGroup,
				TokenVersion:        sess.TokenVersion,
				CurrentVerAcked:     true,
				AuthEpoch:           sess.UserAuthEpoch,
				Status:              sess.Status,
				PrevVerGraceUntilMs: prevGraceUntil,
				ExpiresAtMs:         sess.ExpiresAtMs,
			}, s.sessionCacheTTL(sess))
		} else {
			_ = s.sessionStore.SyncSessionCache(ctx, sess, s.sessionCacheTTL(sess), prevGraceUntil)
		}
	} else if claims.TokenVersion == sess.TokenVersion-1 && nowMs <= prevGraceUntil {
		_ = s.sessionStore.SyncSessionCache(ctx, sess, s.sessionCacheTTL(sess), prevGraceUntil)
	} else {
		_ = s.sessionStore.SyncSessionCache(ctx, sess, s.sessionCacheTTL(sess), 0)
		return nil, servererrs.ErrSessionRevoked.WrapMsg("access token version superseded")
	}

	return &sessionrpc.ValidateAccessTokenResp{
		UserID:        sess.UserID,
		SessionID:     sess.SessionID,
		DeviceID:      sess.DeviceID,
		Platform:      sess.Platform,
		PlatformGroup: sess.PlatformGroup,
		TokenVersion:  sess.TokenVersion,
		AuthEpoch:     sess.UserAuthEpoch,
	}, nil
}

func (s *userServer) LogoutSession(ctx context.Context, req *sessionrpc.LogoutSessionReq) (*sessionrpc.LogoutSessionResp, error) {
	if req == nil {
		return nil, errs.ErrArgs.WrapMsg("request is nil")
	}
	targetUserID, err := resolveAuthenticatedUser(ctx, req.UserID)
	if err != nil {
		return nil, err
	}
	if targetUserID == "" {
		return nil, errs.ErrArgs.WrapMsg("userID is required")
	}
	sid := strings.TrimSpace(req.SessionID)
	if sid == "" {
		sid = extractMetadataValue(ctx, MetaSessionID)
	}
	if sid == "" || s.sessionStore == nil {
		s.revokeAllUserSessionsAndNotify(ctx, targetUserID, "", model.RevokeReasonLogout, false)
		return &sessionrpc.LogoutSessionResp{Revoked: true}, nil
	}
	sess, err := s.sessionStore.TakeBySessionID(ctx, sid)
	if err != nil && !errors.Is(err, errs.ErrRecordNotFound) {
		return nil, err
	}
	if sess != nil && sess.UserID == targetUserID && sess.Status == model.SessionStatusActive {
		s.revokeSessionSliceAndNotify(
			ctx, targetUserID, []*model.UserSession{sess},
			model.RevokeReasonLogout, "",
			constant.KickOffLogout, pbmeeting.KickOffReason_Logout,
		)
		s.publishDevicesChanged(ctx, targetUserID, "logout", sess.Platform, sess.DeviceName)
	}
	return &sessionrpc.LogoutSessionResp{Revoked: true}, nil
}

func (s *userServer) ListUserSessions(ctx context.Context, req *sessionrpc.ListUserSessionsReq) (*sessionrpc.ListUserSessionsResp, error) {
	if req == nil {
		return &sessionrpc.ListUserSessionsResp{Sessions: []sessionrpc.SessionDTO{}}, nil
	}
	targetUserID, err := resolveAuthenticatedUser(ctx, req.UserID)
	if err != nil {
		return nil, err
	}
	if targetUserID == "" {
		return nil, errs.ErrArgs.WrapMsg("userID is required")
	}
	if s.sessionStore == nil {
		return &sessionrpc.ListUserSessionsResp{Sessions: []sessionrpc.SessionDTO{}}, nil
	}
	curSid := strings.TrimSpace(req.CurrentSessionID)
	if curSid == "" {
		curSid = extractMetadataValue(ctx, MetaSessionID)
	}
	active, err := s.sessionStore.ListActiveByUserID(ctx, targetUserID)
	if err != nil {
		return nil, err
	}
	return &sessionrpc.ListUserSessionsResp{
		Sessions: s.buildSessionDTOs(ctx, targetUserID, active, curSid, ""),
	}, nil
}

func (s *userServer) RevokeSession(ctx context.Context, req *sessionrpc.RevokeSessionReq) (*sessionrpc.RevokeSessionResp, error) {
	if req == nil || strings.TrimSpace(req.TargetSessionID) == "" {
		return nil, errs.ErrArgs.WrapMsg("sessionID is required")
	}
	if s.sessionStore == nil {
		return &sessionrpc.RevokeSessionResp{Revoked: false}, nil
	}
	targetUserID, err := resolveAuthenticatedUser(ctx, req.UserID)
	if err != nil {
		return nil, err
	}
	sess, err := s.sessionStore.TakeBySessionID(ctx, strings.TrimSpace(req.TargetSessionID))
	if err != nil || sess == nil {
		return &sessionrpc.RevokeSessionResp{Revoked: false}, nil
	}
	if targetUserID != "" && sess.UserID != targetUserID {
		return nil, errs.ErrNoPermission.WrapMsg("cannot revoke session owned by another user")
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = model.RevokeReasonTokenRevoked
	}
	if sess.Status == model.SessionStatusActive {
		s.revokeSessionSliceAndNotify(
			ctx, sess.UserID, []*model.UserSession{sess},
			reason, strings.TrimSpace(req.CurrentSessionID),
			constant.KickOffLogout, pbmeeting.KickOffReason_Logout,
		)
		s.publishDevicesChanged(ctx, sess.UserID, "revoked", sess.Platform, sess.DeviceName)
	}
	return &sessionrpc.RevokeSessionResp{Revoked: true}, nil
}

func (s *userServer) RevokeAllUserSessions(ctx context.Context, req *sessionrpc.RevokeAllUserSessionsReq) (*sessionrpc.RevokeAllUserSessionsResp, error) {
	if req == nil || strings.TrimSpace(req.UserID) == "" {
		return nil, errs.ErrArgs.WrapMsg("userID is required")
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = model.RevokeReasonAdminKick
	}
	account := ""
	if users, err := s.userStorageHandler.FindByUserIDs(ctx, []string{req.UserID}); err == nil && len(users) > 0 && users[0] != nil {
		account = users[0].Account
	}
	kicked := s.revokeAllUserSessionsAndNotify(ctx, strings.TrimSpace(req.UserID), account, reason, req.BumpEpoch)
	return &sessionrpc.RevokeAllUserSessionsResp{KickedSessions: kicked}, nil
}

func (s *userServer) SetUserAccountStatus(ctx context.Context, req *sessionrpc.SetUserAccountStatusReq) (*sessionrpc.SetUserAccountStatusResp, error) {
	if req == nil || strings.TrimSpace(req.UserID) == "" {
		return nil, errs.ErrArgs.WrapMsg("userID is required")
	}
	uid := strings.TrimSpace(req.UserID)
	users, err := s.userStorageHandler.FindWithError(ctx, []string{uid})
	if err != nil || len(users) == 0 || users[0] == nil {
		return nil, servererrs.ErrUserAccountNotFoundErr.WrapMsg("user not found")
	}
	epoch, err := s.userStorageHandler.UpdateStatusAndBumpEpoch(ctx, uid, users[0].Account, req.Status)
	if err != nil {
		return nil, err
	}
	if s.sessionStore != nil {
		_ = s.sessionStore.SyncUserEpochCache(ctx, uid, epoch, req.Status, 24*time.Hour)
	}
	kicked := 0
	if req.Status == model.UserStatusDisabled {
		kicked = s.revokeAllUserSessionsAndNotify(ctx, uid, users[0].Account, model.RevokeReasonAccountDisabled, false)
	}
	return &sessionrpc.SetUserAccountStatusResp{Updated: true, KickedSessions: kicked}, nil
}

func (s *userServer) AckSessionVersion(ctx context.Context, req *sessionrpc.AckSessionVersionReq) (*sessionrpc.AckSessionVersionResp, error) {
	if req == nil || s.sessionStore == nil || strings.TrimSpace(req.SessionID) == "" || req.TokenVersion <= 0 {
		return &sessionrpc.AckSessionVersionResp{Ok: false}, nil
	}
	sess, err := s.sessionStore.TakeBySessionID(ctx, strings.TrimSpace(req.SessionID))
	if err != nil || sess == nil || sess.TokenVersion != req.TokenVersion || sess.CurrentVerAcked {
		return &sessionrpc.AckSessionVersionResp{Ok: true}, nil
	}
	err = s.sessionStore.MarkCurrentVerAcked(ctx, sess.SessionID, req.TokenVersion, &cache.SessionCacheEntry{
		UserID:              sess.UserID,
		DeviceID:            sess.DeviceID,
		Platform:            sess.Platform,
		PlatformGroup:       sess.PlatformGroup,
		TokenVersion:        sess.TokenVersion,
		CurrentVerAcked:     true,
		AuthEpoch:           sess.UserAuthEpoch,
		Status:              sess.Status,
		PrevVerGraceUntilMs: sess.PrevRotatedAtMs + s.accessVersionGraceMs(),
		ExpiresAtMs:         sess.ExpiresAtMs,
	}, s.sessionCacheTTL(sess))
	if err != nil {
		return nil, err
	}
	return &sessionrpc.AckSessionVersionResp{Ok: true}, nil
}
