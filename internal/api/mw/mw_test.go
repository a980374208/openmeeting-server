package mw

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/cache"
	cacheRedis "github.com/openimsdk/openmeeting-server/pkg/common/storage/cache/redis"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/controller"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/database"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/common/token"
	"github.com/openimsdk/openmeeting-server/pkg/sessionrpc"
	"github.com/openimsdk/protocol/constant"
	"github.com/openimsdk/tools/errs"
	redis "github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

type fakeSessionAuthClient struct {
	sessionrpc.SessionAuthServiceClient
	validateResp *sessionrpc.ValidateAccessTokenResp
	validateErr  error
}

func (f *fakeSessionAuthClient) ValidateAccessToken(_ context.Context, _ *sessionrpc.ValidateAccessTokenReq, _ ...grpc.CallOption) (*sessionrpc.ValidateAccessTokenResp, error) {
	return f.validateResp, f.validateErr
}

func TestMWCheckTokenAndWS503IsolationAndSessionHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tok := token.NewWithOptions(token.TokenOptions{
		Secret:  "mw-test-secret",
		Expires: 2 * time.Hour,
	})
	validJWT, _, err := tok.CreateAccessToken(token.AccessClaims{
		UserID:        "10000",
		SessionID:     "sess_win",
		DeviceID:      "dev_win",
		Platform:      "windows",
		PlatformGroup: "desktop",
		TokenVersion:  1,
		AuthEpoch:     1,
	}, time.Hour)
	if err != nil {
		t.Fatalf("CreateAccessToken failed: %v", err)
	}
	expiredJWT, _, err := tok.CreateAccessToken(token.AccessClaims{
		UserID:    "10000",
		SessionID: "sess_win",
	}, -time.Minute)
	if err != nil {
		t.Fatalf("CreateAccessToken expired failed: %v", err)
	}

	fakeSC := &fakeSessionAuthClient{}
	mwApi := NewWithSession(fakeSC, tok, nil, config.TokenConfig{})

	r := gin.New()
	r.GET("/api/ping", mwApi.CheckToken, func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"userID":    c.GetString(constant.OpUserID),
			"sessionID": c.GetString(CtxSessionID),
			"deviceID":  c.GetString(CtxDeviceID),
			"platform":  c.GetString(CtxPlatform),
			"customHdr": c.Value(constant.RpcCustomHeader),
		})
	})
	r.GET("/ws/events", mwApi.CheckTokenWS, func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	// 1. Valid session JWT populates session headers & context.
	fakeSC.validateResp = &sessionrpc.ValidateAccessTokenResp{
		UserID:        "10000",
		SessionID:     "sess_win",
		DeviceID:      "dev_win",
		Platform:      "windows",
		PlatformGroup: "desktop",
		TokenVersion:  1,
		AuthEpoch:     1,
	}
	reqOK := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
	reqOK.Header.Set("token", validJWT)
	wOK := httptest.NewRecorder()
	r.ServeHTTP(wOK, reqOK)
	if wOK.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid token, got %d body=%s", wOK.Code, wOK.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(wOK.Body.Bytes(), &body)
	if body["sessionID"] != "sess_win" || body["deviceID"] != "dev_win" || body["platform"] != "windows" {
		t.Fatalf("unexpected bound session context: %+v", body)
	}

	sessionless, _, err := tok.CreateAccessToken(token.AccessClaims{UserID: "10000"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/ping", "/ws/events"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("token", sessionless)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if path == "/ws/events" {
			if w.Code != http.StatusUnauthorized {
				t.Fatal("WS accepted sessionless token")
			}
		} else {
			var rejection struct{ ErrCode int }
			if json.Unmarshal(w.Body.Bytes(), &rejection) != nil || rejection.ErrCode == 0 {
				t.Fatal("HTTP accepted sessionless token")
			}
		}
	}

	// 2. Expired Access Token on /ws/events -> HTTP 401 token_expired.
	reqExpWS := httptest.NewRequest(http.MethodGet, "/ws/events", nil)
	reqExpWS.Header.Set("token", expiredJWT)
	wExpWS := httptest.NewRecorder()
	r.ServeHTTP(wExpWS, reqExpWS)
	if wExpWS.Code != http.StatusUnauthorized || wExpWS.Header().Get("X-Api-Status-Code") != "token_expired" {
		t.Fatalf("expected 401 token_expired, got code=%d hdr=%s", wExpWS.Code, wExpWS.Header().Get("X-Api-Status-Code"))
	}

	// 3. Password changed revocation -> WS HTTP 401 password_changed.
	fakeSC.validateResp = nil
	fakeSC.validateErr = servererrs.ErrPasswordChanged.WrapMsg("password changed")
	reqPwdWS := httptest.NewRequest(http.MethodGet, "/ws/events", nil)
	reqPwdWS.Header.Set("token", validJWT)
	wPwdWS := httptest.NewRecorder()
	r.ServeHTTP(wPwdWS, reqPwdWS)
	if wPwdWS.Code != http.StatusUnauthorized || wPwdWS.Header().Get("X-Api-Status-Code") != "password_changed" {
		t.Fatalf("expected 401 password_changed, got code=%d hdr=%s", wPwdWS.Code, wPwdWS.Header().Get("X-Api-Status-Code"))
	}

	// 4. Transient backend outage (non-auth error) -> HTTP 503 on both HTTP and WS (never 1501 / 401).
	fakeSC.validateErr = errors.New("dial tcp 127.0.0.1:10110: connection refused")
	reqOutageHTTP := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
	reqOutageHTTP.Header.Set("token", validJWT)
	wOutageHTTP := httptest.NewRecorder()
	r.ServeHTTP(wOutageHTTP, reqOutageHTTP)
	if wOutageHTTP.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on transient HTTP auth backend outage, got %d", wOutageHTTP.Code)
	}
	reqOutageWS := httptest.NewRequest(http.MethodGet, "/ws/events", nil)
	reqOutageWS.Header.Set("token", validJWT)
	wOutageWS := httptest.NewRecorder()
	r.ServeHTTP(wOutageWS, reqOutageWS)
	if wOutageWS.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on transient WS auth backend outage, got %d", wOutageWS.Code)
	}
}

func TestDualBucketLimiter(t *testing.T) {
	limiter := NewDualBucketLimiter(nil, "refresh", 2, 3, time.Minute)

	// Per-token limit blocks after 2 calls on different IPs.
	if !limiter.Allow(context.Background(), "tok_A", "192.0.2.1") {
		t.Fatalf("call 1 should pass")
	}
	if !limiter.Allow(context.Background(), "tok_A", "192.0.2.2") {
		t.Fatalf("call 2 on other IP should pass")
	}
	if limiter.Allow(context.Background(), "tok_A", "192.0.2.3") {
		t.Fatalf("call 3 on tok_A exceeded per-token max=2")
	}
}

type revokedSessionDB struct{ database.Session }

func (revokedSessionDB) RevokeBySessionIDs(context.Context, []string, string, int64, time.Time) error {
	return nil
}

type sessionRedisCommands struct {
	redis.UniversalClient
	values map[string]string
}

func (r sessionRedisCommands) Set(_ context.Context, key string, val interface{}, _ time.Duration) *redis.StatusCmd {
	r.values[key] = string(val.([]byte))
	return redis.NewStatusResult("OK", nil)
}
func (r sessionRedisCommands) MGet(_ context.Context, keys ...string) *redis.SliceCmd {
	out := make([]interface{}, len(keys))
	for i, k := range keys {
		if v, ok := r.values[k]; ok {
			out[i] = v
		}
	}
	return redis.NewSliceResult(out, nil)
}
func TestRevokedSessionRedisHotPath(t *testing.T) {
	r := sessionRedisCommands{values: map[string]string{}}
	sc := cacheRedis.NewSession(r, "test")
	store := controller.NewSession(revokedSessionDB{}, sc)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	m := NewWithSession(nil, nil, r, config.TokenConfig{})
	if err := store.SyncUserEpochCache(c, "owner", 1, model.UserStatusActive, time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, reason := range []string{model.RevokeReasonLogout, model.RevokeReasonDuplicatedLogin, model.RevokeReasonReuseDetected} {
		if err := store.RevokeBySessionIDs(c, "owner", []string{"sid"}, reason, 0, time.Now(), time.Hour); err != nil {
			t.Fatal(err)
		}
		sess, _, err := cacheRedis.GetSessionAndUserEpochDirect(c, r, "sid", "owner")
		if err != nil || sess == nil || sess.UserID != "owner" {
			t.Fatal("missing tombstone owner")
		}
		_, err = m.validateSession(c, &token.AccessClaims{UserID: "owner", SessionID: "sid"}, "")
		if err == nil || err.Error() != controller.MapRevokeReasonErr(reason).Error() {
			t.Fatalf("reason %s: %v", reason, err)
		}
	}
	if err := sc.SetSessionCache(c, "sid", &cache.SessionCacheEntry{Status: model.SessionStatusActive}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := m.validateSession(c, &token.AccessClaims{UserID: "owner", SessionID: "sid"}, ""); err == nil {
		t.Fatal("ownerless active session accepted")
	}
}

type blockingAckSessionClient struct {
	*fakeSessionAuthClient
	ackStarted chan struct{}
	ackRelease chan struct{}
	ackCount   int32
}

func (b *blockingAckSessionClient) AckSessionVersion(_ context.Context, _ *sessionrpc.AckSessionVersionReq, _ ...grpc.CallOption) (*sessionrpc.AckSessionVersionResp, error) {
	if atomic.AddInt32(&b.ackCount, 1) == 1 {
		close(b.ackStarted)
		<-b.ackRelease
	}
	return &sessionrpc.AckSessionVersionResp{}, nil
}

func TestValidateSessionDeduplicatesConcurrentAck(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := sessionRedisCommands{values: map[string]string{}}
	sc := cacheRedis.NewSession(r, "test")
	store := controller.NewSession(revokedSessionDB{}, sc)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	if err := store.SyncUserEpochCache(c, "u_ack", 1, model.UserStatusActive, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := sc.SetSessionCache(c, "sid_ack", &cache.SessionCacheEntry{
		UserID:          "u_ack",
		DeviceID:        "dev_ack",
		Platform:        "windows",
		PlatformGroup:   "desktop",
		TokenVersion:    3,
		CurrentVerAcked: false,
		AuthEpoch:       1,
		Status:          model.SessionStatusActive,
		ExpiresAtMs:     time.Now().Add(time.Hour).UnixMilli(),
	}, time.Hour); err != nil {
		t.Fatal(err)
	}
	ackCli := &blockingAckSessionClient{
		fakeSessionAuthClient: &fakeSessionAuthClient{},
		ackStarted:            make(chan struct{}),
		ackRelease:            make(chan struct{}),
	}
	m := NewWithSession(ackCli, nil, r, config.TokenConfig{})
	claims := &token.AccessClaims{UserID: "u_ack", SessionID: "sid_ack", TokenVersion: 3, AuthEpoch: 1}

	if _, err := m.validateSession(c, claims, ""); err != nil {
		t.Fatalf("first validateSession failed: %v", err)
	}
	<-ackCli.ackStarted
	for i := 0; i < 8; i++ {
		if _, err := m.validateSession(c, claims, ""); err != nil {
			t.Fatalf("concurrent validateSession %d failed: %v", i, err)
		}
	}
	time.Sleep(20 * time.Millisecond)
	close(ackCli.ackRelease)
	time.Sleep(20 * time.Millisecond)
	if got := atomic.LoadInt32(&ackCli.ackCount); got != 1 {
		t.Fatalf("expected 1 coalesced AckSessionVersion call, got %d", got)
	}
}

type legacySessionDB struct {
	database.Session
	created []*model.UserSession
}

func (d *legacySessionDB) Create(_ context.Context, session *model.UserSession) error {
	cp := *session
	d.created = append(d.created, &cp)
	return nil
}

func assertMWCode(t *testing.T, err error, want int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error code %d, got nil", want)
	}
	ce, ok := errs.Unwrap(err).(errs.CodeError)
	if !ok || ce.Code() != want {
		t.Fatalf("expected error code %d, got %v", want, err)
	}
}

func TestRedisHotPathRejectsLegacySessionsAndExpiryBoundaries(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := sessionRedisCommands{values: map[string]string{}}
	sc := cacheRedis.NewSession(r, "test")
	db := &legacySessionDB{}
	store := controller.NewSession(db, sc)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	m := NewWithSession(nil, nil, r, config.TokenConfig{})

	if err := store.SyncUserEpochCache(c, "u_leg", 1, model.UserStatusActive, time.Hour); err != nil {
		t.Fatal(err)
	}

	nowMs := time.Now().UnixMilli()
	futureExpMs := nowMs + int64(time.Hour/time.Millisecond)

	// Verify controller.Create persists LegacySingleToken into Redis cache and mw hot path rejects it.
	legacyFlagSess := &model.UserSession{
		SessionID:         "sid_legacy_flag",
		UserID:            "u_leg",
		DeviceID:          "dev_normal",
		Platform:          "windows",
		PlatformGroup:     "desktop",
		LegacySingleToken: true,
		TokenVersion:      1,
		CurrentVerAcked:   true,
		UserAuthEpoch:     1,
		Status:            model.SessionStatusActive,
		ExpiresAtMs:       futureExpMs,
	}
	if err := store.Create(c, legacyFlagSess, time.Hour); err != nil {
		t.Fatalf("store.Create failed: %v", err)
	}
	_, err := m.validateSessionAt(c, &token.AccessClaims{
		UserID: "u_leg", SessionID: legacyFlagSess.SessionID, TokenVersion: 1, AuthEpoch: 1,
	}, "", nowMs)
	assertMWCode(t, err, servererrs.SessionRevokedError)

	// Direct Redis cache negative cases for legacy metadata shapes.
	for _, tc := range []struct {
		name  string
		sid   string
		entry *cache.SessionCacheEntry
	}{
		{
			name: "empty_device_id",
			sid:  "sid_empty_dev",
			entry: &cache.SessionCacheEntry{
				UserID: "u_leg", DeviceID: " ", Platform: "windows", PlatformGroup: "desktop",
				TokenVersion: 1, AuthEpoch: 1, Status: model.SessionStatusActive, ExpiresAtMs: futureExpMs,
			},
		},
		{
			name: "legacy_device_prefix",
			sid:  "sid_leg_dev",
			entry: &cache.SessionCacheEntry{
				UserID: "u_leg", DeviceID: "legacy_1234", Platform: "windows", PlatformGroup: "desktop",
				TokenVersion: 1, AuthEpoch: 1, Status: model.SessionStatusActive, ExpiresAtMs: futureExpMs,
			},
		},
		{
			name: "legacy_platform",
			sid:  "sid_leg_plat",
			entry: &cache.SessionCacheEntry{
				UserID: "u_leg", DeviceID: "dev_ok", Platform: "legacy", PlatformGroup: "desktop",
				TokenVersion: 1, AuthEpoch: 1, Status: model.SessionStatusActive, ExpiresAtMs: futureExpMs,
			},
		},
		{
			name: "legacy_platform_group",
			sid:  "sid_leg_pg",
			entry: &cache.SessionCacheEntry{
				UserID: "u_leg", DeviceID: "dev_ok", Platform: "windows", PlatformGroup: "Legacy",
				TokenVersion: 1, AuthEpoch: 1, Status: model.SessionStatusActive, ExpiresAtMs: futureExpMs,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := sc.SetSessionCache(c, tc.sid, tc.entry, time.Hour); err != nil {
				t.Fatal(err)
			}
			_, err := m.validateSessionAt(c, &token.AccessClaims{
				UserID: "u_leg", SessionID: tc.sid, TokenVersion: 1, AuthEpoch: 1,
			}, "", nowMs)
			assertMWCode(t, err, servererrs.SessionRevokedError)
		})
	}

	// Expiry boundary tests on Redis hot path: ExpiresAtMs == 0 and ExpiresAtMs == nowMs rejected; nowMs+1 accepted.
	for _, tc := range []struct {
		name      string
		expMs     int64
		checkAtMs int64
		wantErr   bool
	}{
		{name: "zero_expiry_rejected", expMs: 0, checkAtMs: nowMs, wantErr: true},
		{name: "exact_expiry_rejected", expMs: nowMs, checkAtMs: nowMs, wantErr: true},
		{name: "before_expiry_accepted", expMs: nowMs + 1, checkAtMs: nowMs, wantErr: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sid := "sid_" + tc.name
			if err := sc.SetSessionCache(c, sid, &cache.SessionCacheEntry{
				UserID: "u_leg", DeviceID: "dev_modern", Platform: "windows", PlatformGroup: "desktop",
				TokenVersion: 1, CurrentVerAcked: true, AuthEpoch: 1, Status: model.SessionStatusActive,
				ExpiresAtMs: tc.expMs,
			}, time.Hour); err != nil {
				t.Fatal(err)
			}
			_, err := m.validateSessionAt(c, &token.AccessClaims{
				UserID: "u_leg", SessionID: sid, TokenVersion: 1, AuthEpoch: 1,
			}, "", tc.checkAtMs)
			if tc.wantErr {
				assertMWCode(t, err, servererrs.RefreshTokenExpiredError)
			} else if err != nil {
				t.Fatalf("expected acceptance before expiry, got %v", err)
			}
		})
	}
}
