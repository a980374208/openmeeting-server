package mw

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	cmConstant "github.com/openimsdk/openmeeting-server/pkg/common/constant"
	"github.com/openimsdk/openmeeting-server/pkg/common/inflight"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/cache"
	redisCache "github.com/openimsdk/openmeeting-server/pkg/common/storage/cache/redis"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/controller"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/common/token"
	"github.com/openimsdk/openmeeting-server/pkg/sessionrpc"
	"github.com/openimsdk/protocol/constant"
	pbuser "github.com/openimsdk/protocol/openmeeting/user"
	"github.com/openimsdk/tools/apiresp"
	"github.com/openimsdk/tools/errs"
	"github.com/openimsdk/tools/log"
	goredis "github.com/redis/go-redis/v9"
)

const (
	CtxSessionID     = "cohavora_session_id"
	CtxDeviceID      = "cohavora_device_id"
	CtxPlatform      = "cohavora_platform"
	CtxPlatformGroup = "cohavora_platform_group"

	metaSessionID = "cohavora-session-id"
	metaDeviceID  = "cohavora-device-id"
	metaPlatform  = "cohavora-platform"
)

type MW struct {
	client           pbuser.UserClient
	sessionClient    sessionrpc.SessionAuthServiceClient
	tokenVerify      *token.Token
	rdb              goredis.UniversalClient
	allowLegacyToken bool
	accessVerGraceMs int64
	ackGroup         inflight.Group[struct{}]
}

func New(c pbuser.UserClient, t *token.Token) *MW {
	return &MW{
		client:           c,
		tokenVerify:      t,
		allowLegacyToken: true,
		accessVerGraceMs: 30_000,
	}
}

func NewWithSession(c pbuser.UserClient, sc sessionrpc.SessionAuthServiceClient, t *token.Token, rdb goredis.UniversalClient, tokCfg config.TokenConfig) *MW {
	allowLegacy := true
	if tokCfg.AllowLegacyToken != nil {
		allowLegacy = *tokCfg.AllowLegacyToken
	}
	graceMs := int64(tokCfg.AccessVersionGraceSeconds) * 1000
	if graceMs <= 0 {
		graceMs = 30_000
	}
	return &MW{
		client:           c,
		sessionClient:    sc,
		tokenVerify:      t,
		rdb:              rdb,
		allowLegacyToken: allowLegacy,
		accessVerGraceMs: graceMs,
	}
}

func (o *MW) parseClaims(c *gin.Context) (*token.AccessClaims, string, error) {
	userToken := strings.TrimSpace(c.GetHeader("token"))
	if userToken == "" {
		return nil, "", errs.ErrArgs.WrapMsg("token is empty")
	}
	claims, err := o.tokenVerify.ParseAccessToken(userToken)
	if err != nil {
		return nil, "", err
	}
	return claims, userToken, nil
}

func isAuthRejectionCode(code int) bool {
	if code >= errs.TokenExpiredError && code <= errs.TokenNotExistError {
		return true
	}
	switch code {
	case servererrs.ArgsError,
		servererrs.NotFoundUserTokenErr,
		servererrs.KickOffMeetingError,
		servererrs.RefreshTokenInvalidError,
		servererrs.AccountDisabledError,
		servererrs.PasswordChangedError,
		servererrs.SessionRevokedError,
		servererrs.RefreshTokenExpiredError,
		servererrs.RefreshTokenReuseError:
		return true
	default:
		return false
	}
}

func wsReasonForError(code int) (statusCode string, msg string) {
	switch code {
	case errs.TokenExpiredError:
		return "token_expired", "access token expired"
	case servererrs.KickOffMeetingError:
		return "duplicated_login", "session replaced by another login"
	case servererrs.AccountDisabledError:
		return "account_disabled", "account has been disabled"
	case servererrs.PasswordChangedError:
		return "password_changed", "password changed, please login again"
	case servererrs.RefreshTokenExpiredError:
		return "refresh_expired", "session expired, please login again"
	case servererrs.SessionRevokedError, servererrs.RefreshTokenReuseError, servererrs.RefreshTokenInvalidError:
		return "token_revoked", "session has been revoked"
	default:
		return "token_invalid", "invalid or expired token"
	}
}

func extractErrCode(err error) int {
	if ce, ok := errs.Unwrap(err).(errs.CodeError); ok {
		return ce.Code()
	}
	return 0
}

func (o *MW) CheckToken(c *gin.Context) {
	claims, userToken, err := o.parseClaims(c)
	if err != nil {
		c.Abort()
		apiresp.GinError(c, errs.WrapMsg(err, "parse token failed, invalid token"))
		return
	}
	resolved, err := o.validateSession(c, claims, userToken)
	if err != nil {
		code := extractErrCode(err)
		if !isAuthRejectionCode(code) {
			log.ZWarn(c, "http auth validation backend unavailable", err)
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
				"errCode": servererrs.ServerInternalError,
				"errMsg":  "authentication service temporarily unavailable",
			})
			return
		}
		c.Abort()
		apiresp.GinError(c, err)
		return
	}
	o.bindSessionContext(c, resolved)
}

// CheckTokenWS enforces token validation for WebSocket upgrade routes and returns
// standard HTTP 401/503 responses instead of HTTP 200 JSON so WS clients reliably
// distinguish recoverable access expiry (token_expired) vs session kick vs 503 outage.
func (o *MW) CheckTokenWS(c *gin.Context) {
	claims, userToken, err := o.parseClaims(c)
	if err != nil {
		code := extractErrCode(err)
		wsCode, wsMsg := wsReasonForError(code)
		if code == 0 {
			code = errs.TokenInvalidError
		}
		c.Header("X-Api-Status-Code", wsCode)
		c.Header("X-Api-Message", wsMsg)
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
			"code":    wsCode,
			"errCode": code,
			"message": wsMsg,
		})
		return
	}
	resolved, err := o.validateSession(c, claims, userToken)
	if err != nil {
		code := extractErrCode(err)
		if isAuthRejectionCode(code) {
			wsCode, wsMsg := wsReasonForError(code)
			c.Header("X-Api-Status-Code", wsCode)
			c.Header("X-Api-Message", wsMsg)
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"code":    wsCode,
				"errCode": code,
				"message": wsMsg,
			})
			return
		}
		log.ZWarn(c, "ws token validation backend unavailable", err)
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
			"code":    "service_unavailable",
			"message": "authentication service temporarily unavailable",
		})
		return
	}
	o.bindSessionContext(c, resolved)
}

func (o *MW) validateSession(c *gin.Context, claims *token.AccessClaims, rawToken string) (*sessionrpc.ValidateAccessTokenResp, error) {
	// Legacy JWT without sessionID claim.
	if claims.SessionID == "" {
		if !o.allowLegacyToken {
			return nil, errs.ErrTokenInvalid.WrapMsg("legacy token disabled")
		}
		if o.rdb != nil {
			_, epochEntry, rErr := redisCache.GetSessionAndUserEpochDirect(c, o.rdb, "", claims.UserID)
			if rErr == nil && epochEntry != nil {
				if epochEntry.Status == model.UserStatusDisabled {
					return nil, servererrs.ErrAccountDisabled.WrapMsg("account is disabled")
				}
				if epochEntry.AuthEpoch > claims.AuthEpoch {
					return nil, servererrs.ErrPasswordChanged.WrapMsg("credentials expired")
				}
			}
		}
		if err := o.isValidLegacyToken(c, claims.UserID, rawToken); err != nil {
			return nil, err
		}
		return &sessionrpc.ValidateAccessTokenResp{
			UserID:        claims.UserID,
			Platform:      model.PlatformLegacy,
			PlatformGroup: model.PlatformGroupLegacy,
			AuthEpoch:     claims.AuthEpoch,
		}, nil
	}

	// Fast path: direct Redis MGET without extra gRPC hop.
	if o.rdb != nil {
		sessEntry, epochEntry, rErr := redisCache.GetSessionAndUserEpochDirect(c, o.rdb, claims.SessionID, claims.UserID)
		if rErr == nil && sessEntry != nil && epochEntry != nil {
			if epochEntry.Status == model.UserStatusDisabled {
				return nil, servererrs.ErrAccountDisabled.WrapMsg("account is disabled")
			}
			if sessEntry.UserID != claims.UserID && !(sessEntry.UserID == "" && sessEntry.Status == model.SessionStatusRevoked) {
				return nil, errs.ErrTokenInvalid.WrapMsg("session owner mismatch")
			}
			if sessEntry.Status != model.SessionStatusActive {
				return nil, controller.MapRevokeReasonErr(sessEntry.RevokedReason)
			}
			if claims.AuthEpoch != epochEntry.AuthEpoch || sessEntry.AuthEpoch != epochEntry.AuthEpoch {
				return nil, servererrs.ErrPasswordChanged.WrapMsg("credentials expired")
			}
			nowMs := time.Now().UnixMilli()
			if sessEntry.ExpiresAtMs > 0 && nowMs > sessEntry.ExpiresAtMs {
				return nil, servererrs.ErrRefreshTokenExpired.WrapMsg("session expired")
			}
			if claims.TokenVersion == sessEntry.TokenVersion {
				if !sessEntry.CurrentVerAcked && o.sessionClient != nil {
					sid := claims.SessionID
					ver := claims.TokenVersion
					opID := c.GetString(constant.OperationID)
					ackKey := fmt.Sprintf("%s:%d", sid, ver)
					go func() {
						_, _ = o.ackGroup.Do(ackKey, func() (struct{}, error) {
							ackCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
							defer cancel()
							if opID != "" {
								ackCtx = context.WithValue(ackCtx, constant.OperationID, opID)
							}
							_, err := o.sessionClient.AckSessionVersion(ackCtx, &sessionrpc.AckSessionVersionReq{
								SessionID:    sid,
								TokenVersion: ver,
							})
							return struct{}{}, err
						})
					}()
				}
				return sessionRespFromCache(claims, sessEntry), nil
			}
			if claims.TokenVersion == sessEntry.TokenVersion-1 && nowMs <= sessEntry.PrevVerGraceUntilMs {
				return sessionRespFromCache(claims, sessEntry), nil
			}
			return nil, servererrs.ErrSessionRevoked.WrapMsg("access token version superseded")
		}
	}

	// Cache miss or Redis outage: source of truth fallback via User-RPC MongoDB.
	if o.sessionClient != nil {
		return o.sessionClient.ValidateAccessToken(c, &sessionrpc.ValidateAccessTokenReq{Token: rawToken})
	}
	if err := o.isValidLegacyToken(c, claims.UserID, rawToken); err != nil {
		return nil, err
	}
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

func sessionRespFromCache(claims *token.AccessClaims, entry *cache.SessionCacheEntry) *sessionrpc.ValidateAccessTokenResp {
	return &sessionrpc.ValidateAccessTokenResp{
		UserID:        entry.UserID,
		SessionID:     claims.SessionID,
		DeviceID:      entry.DeviceID,
		Platform:      entry.Platform,
		PlatformGroup: entry.PlatformGroup,
		TokenVersion:  entry.TokenVersion,
		AuthEpoch:     entry.AuthEpoch,
	}
}

func (o *MW) isValidLegacyToken(c *gin.Context, userID, userToken string) error {
	if o.client == nil {
		return errs.ErrInternalServer.WrapMsg("user rpc unavailable")
	}
	resp, err := o.client.GetUserToken(c, &pbuser.GetUserTokenReq{UserID: userID})
	if err != nil {
		return err
	}
	if resp.Token == cmConstant.KickOffMeetingMsg {
		return servererrs.ErrKickOffMeeting.WrapMsg("kick off meeting, please login again")
	}
	if resp.Token != "" && resp.Token != userToken {
		log.ZDebug(c, "token not match", "userID", userID)
		return servererrs.ErrKickOffMeeting.WrapMsg("kick off meeting for login duplicated, please login again")
	}
	if resp.Token == "" || resp.Token != userToken {
		return errs.ErrTokenExpired.Wrap()
	}
	return nil
}

func (o *MW) bindSessionContext(c *gin.Context, sess *sessionrpc.ValidateAccessTokenResp) {
	SetToken(c, sess.UserID)
	c.Set(CtxSessionID, sess.SessionID)
	c.Set(CtxDeviceID, sess.DeviceID)
	c.Set(CtxPlatform, sess.Platform)
	c.Set(CtxPlatformGroup, sess.PlatformGroup)

	if sess.SessionID != "" || sess.DeviceID != "" || sess.Platform != "" {
		inherited, _ := c.Value(constant.RpcCustomHeader).([]string)
		keys := append(append([]string(nil), inherited...), metaSessionID, metaDeviceID, metaPlatform)
		c.Set(constant.RpcCustomHeader, keys)
		c.Set(metaSessionID, []string{sess.SessionID})
		c.Set(metaDeviceID, []string{sess.DeviceID})
		c.Set(metaPlatform, []string{sess.Platform})
	}
}

func SetToken(c *gin.Context, userID string) {
	c.Set(constant.OpUserID, userID)
}
