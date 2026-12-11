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
	pbuser "github.com/openimsdk/protocol/openmeeting/user"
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
	mwApi := NewWithSession(pbuser.UserClient(nil), fakeSC, tok, nil, config.TokenConfig{})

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
	m := NewWithSession(nil, nil, nil, r, config.TokenConfig{})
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
		TokenVersion:    3,
		CurrentVerAcked: false,
		AuthEpoch:       1,
		Status:          model.SessionStatusActive,
	}, time.Hour); err != nil {
		t.Fatal(err)
	}
	ackCli := &blockingAckSessionClient{
		fakeSessionAuthClient: &fakeSessionAuthClient{},
		ackStarted:            make(chan struct{}),
		ackRelease:            make(chan struct{}),
	}
	m := NewWithSession(nil, ackCli, nil, r, config.TokenConfig{})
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
