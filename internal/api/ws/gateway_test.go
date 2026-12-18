package ws

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/events"
	"github.com/openimsdk/openmeeting-server/pkg/sessionrpc"
	"github.com/openimsdk/protocol/constant"
	"github.com/openimsdk/tools/errs"
	goredis "github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

func TestDeliverToUserSanitizesSessionKickedAndRespectsKeepSessionID(t *testing.T) {
	gw := &Gateway{
		gatewayID: "gw_test",
		conns:     make(map[string]map[string]*clientConn),
		watchers:  make(map[string]map[*clientConn]struct{}),
	}
	oldConn := &clientConn{
		id:        "conn_old",
		userID:    "u1",
		sessionID: "old",
		sendCh:    make(chan []byte, 4),
		closeCh:   make(chan struct{}),
	}
	newConn := &clientConn{
		id:        "conn_new",
		userID:    "u1",
		sessionID: "new", token: "new-jwt-secret-token",
		sendCh:  make(chan []byte, 4),
		closeCh: make(chan struct{}),
	}
	gw.conns["u1"] = map[string]*clientConn{
		oldConn.id: oldConn,
		newConn.id: newConn,
	}

	payload, _ := json.Marshal(events.SessionKickedPayload{
		Reason:        "duplicated_login",
		KeepSessionID: newConn.sessionID,
	})
	rawEnv, _ := json.Marshal(events.Envelope{
		Type:        events.TypeSessionKicked,
		TimestampMs: time.Now().UnixMilli(),
		Payload:     payload,
	})

	// deliverToUser spawns a delayed close goroutine that accesses target.ws;
	// omit ws nil dereference by checking only channel delivery on oldConn vs newConn.
	// Use a separate test helper or verify via mock? Wait: deliverToUser calls target.ws.WriteControl after 150ms.
	// So test completes well within 50ms, OR guard nil ws in deliverToUser!
	gw.deliverToUser("u1", rawEnv)

	select {
	case msg := <-oldConn.sendCh:
		if strings.Contains(string(msg), newConn.token) || strings.Contains(string(msg), "keepToken") {
			t.Fatalf("session.kicked leaked keepToken to kicked client: %s", string(msg))
		}
		var env events.Envelope
		if err := json.Unmarshal(msg, &env); err != nil {
			t.Fatalf("unmarshal kicked envelope failed: %v", err)
		}
		if env.Type != events.TypeSessionKicked {
			t.Fatalf("got type %q, want %q", env.Type, events.TypeSessionKicked)
		}
	case <-time.After(50 * time.Millisecond):
		t.Fatalf("old connection did not receive session.kicked frame")
	}

	select {
	case msg := <-newConn.sendCh:
		t.Fatalf("new connection with keepToken should NOT receive kick frame, got: %s", string(msg))
	default:
	}
}

func TestSlowConsumerClosesConnectionInsteadOfDroppingFrames(t *testing.T) {
	conn := &clientConn{
		id:      "conn_slow",
		userID:  "u_slow",
		sendCh:  make(chan []byte, 1),
		closeCh: make(chan struct{}),
	}
	conn.enqueue([]byte(`{"type":"first"}`))
	select {
	case <-conn.closeCh:
		t.Fatalf("closeCh must stay open while buffer has capacity")
	default:
	}

	// Second enqueue overflows buffer and must close the connection cleanly so client recovers via since_seq.
	conn.enqueue([]byte(`{"type":"overflow"}`))
	select {
	case <-conn.closeCh:
	default:
		t.Fatalf("expected slow consumer enqueue overflow to close connection")
	}
}

func TestMultiPlatformCoexistenceAndTargetedSessionKick(t *testing.T) {
	gw := NewGateway(nil, nil)
	win1 := &clientConn{
		id:            "conn_win_1",
		userID:        "u1",
		sessionID:     "sess_win_1",
		platform:      "windows",
		platformGroup: "desktop",
		token:         "at_win_1",
		sendCh:        make(chan []byte, 4),
		closeCh:       make(chan struct{}),
	}
	android1 := &clientConn{
		id:            "conn_and_1",
		userID:        "u1",
		sessionID:     "sess_and_1",
		platform:      "android",
		platformGroup: "mobile",
		token:         "at_and_1",
		sendCh:        make(chan []byte, 4),
		closeCh:       make(chan struct{}),
	}

	if stale, _ := gw.registerConn(win1); len(stale) != 0 {
		t.Fatalf("unexpected stale connections on first login: %d", len(stale))
	}
	if stale, _ := gw.registerConn(android1); len(stale) != 0 {
		t.Fatalf("expected Windows and Android sessions to coexist, got stale=%d", len(stale))
	}

	// Same sessionID refreshing Access Token replaces socket silently without kicking Android or falsely flagging duplicated login.
	win1Refreshed := &clientConn{
		id:            "conn_win_2",
		userID:        "u1",
		sessionID:     "sess_win_1",
		platform:      "windows",
		platformGroup: "desktop",
		token:         "at_win_2",
		sendCh:        make(chan []byte, 4),
		closeCh:       make(chan struct{}),
	}
	stale, _ := gw.registerConn(win1Refreshed)
	if len(stale) != 1 || stale[0].id != "conn_win_1" {
		t.Fatalf("expected only old same-session connection superseded, got %+v", stale)
	}
	gw.unregisterConn(win1)

	// Target only sess_win_1 -> Android remains untouched.
	payload, _ := json.Marshal(events.SessionKickedPayload{
		Reason:           "duplicated_login",
		TargetSessionIDs: []string{"sess_win_1"},
	})
	rawEnv, _ := json.Marshal(events.Envelope{
		Type:        events.TypeSessionKicked,
		TimestampMs: time.Now().UnixMilli(),
		Payload:     payload,
	})
	gw.deliverToUser("u1", rawEnv)

	select {
	case <-win1Refreshed.sendCh:
	case <-time.After(50 * time.Millisecond):
		t.Fatalf("expected targeted win session to receive session.kicked")
	}
	select {
	case msg := <-android1.sendCh:
		t.Fatalf("expected untargeted android session NOT to be kicked, got %s", string(msg))
	default:
	}

	// Legacy login KeepToken must NOT kick named modern sessions.
	legacyPayload := json.RawMessage("{\"reason\":\"duplicated_login\",\"keepToken\":\"legacy_only_tok\"}")
	legacyEnv, _ := json.Marshal(events.Envelope{
		Type:        events.TypeSessionKicked,
		TimestampMs: time.Now().UnixMilli(),
		Payload:     legacyPayload,
	})
	gw.deliverToUser("u1", legacyEnv)
	select {
	case msg := <-android1.sendCh:
		t.Fatalf("expected modern named session NOT to be kicked by legacy KeepToken, got %s", string(msg))
	default:
	}
}

type fakeWSSessionClient struct {
	sessionrpc.SessionAuthServiceClient
	valErr      error
	calls       int
	valOpIDs    []string
	listResp    *sessionrpc.ListUserSessionsResp
	listErr     error
	listOpIDs   []string
	requireOpID bool
}

func (f *fakeWSSessionClient) ValidateAccessToken(ctx context.Context, _ *sessionrpc.ValidateAccessTokenReq, _ ...grpc.CallOption) (*sessionrpc.ValidateAccessTokenResp, error) {
	f.calls++
	opID, _ := ctx.Value(constant.OperationID).(string)
	f.valOpIDs = append(f.valOpIDs, opID)
	if f.requireOpID && strings.TrimSpace(opID) == "" {
		return nil, errs.ErrArgs.WrapMsg("ctx missing operationID")
	}
	return nil, f.valErr
}

func (f *fakeWSSessionClient) ListUserSessions(ctx context.Context, _ *sessionrpc.ListUserSessionsReq, _ ...grpc.CallOption) (*sessionrpc.ListUserSessionsResp, error) {
	opID, _ := ctx.Value(constant.OperationID).(string)
	f.listOpIDs = append(f.listOpIDs, opID)
	if f.requireOpID && strings.TrimSpace(opID) == "" {
		return nil, errs.ErrArgs.WrapMsg("ctx missing operationID")
	}
	return f.listResp, f.listErr
}

type stubWSRedis struct {
	goredis.UniversalClient
	mgetVals     []any
	mgetErr      error
	publishedCh  string
	publishedRaw string
}

func (s *stubWSRedis) MGet(_ context.Context, keys ...string) *goredis.SliceCmd {
	out := make([]any, len(keys))
	copy(out, s.mgetVals)
	return goredis.NewSliceResult(out, s.mgetErr)
}

func (s *stubWSRedis) Publish(_ context.Context, channel string, message any) *goredis.IntCmd {
	s.publishedCh = channel
	switch v := message.(type) {
	case []byte:
		s.publishedRaw = string(v)
	case string:
		s.publishedRaw = v
	}
	return goredis.NewIntResult(1, nil)
}

func TestGatewayWatchReverseIndexAndShardDispatch(t *testing.T) {
	gw := NewGateway(nil, nil)
	c1 := &clientConn{id: "c1", userID: "u1", sendCh: make(chan []byte, 4), closeCh: make(chan struct{})}
	c2 := &clientConn{id: "c2", userID: "u2", sendCh: make(chan []byte, 4), closeCh: make(chan struct{})}
	gw.registerConn(c1)
	gw.registerConn(c2)

	gw.handlePresenceWatch(c1, clientFrame{FixedUserIDs: []string{"u_target"}, UserIDs: []string{"u_view"}})
	gw.fanoutPresence(events.PresenceRecord{UserID: "u_target", Status: events.PresenceOnline})

	if got := c1.drainPresence(); len(got) != 1 || got[0].UserID != "u_target" {
		t.Fatalf("watcher c1 did not receive target presence: %+v", got)
	}
	if got := c2.drainPresence(); len(got) != 0 {
		t.Fatalf("non-watcher c2 should not receive target presence: %+v", got)
	}

	rawEnv := []byte(`{"type":"call.incoming","timestampMs":1700000000000}`)
	wire, _ := events.MarshalShardedUserEvent("u2", rawEnv)
	gw.handlePubSubMessage(&goredis.Message{
		Channel: events.UserShardPubSubChannel(events.UserShardIndex("u2")),
		Payload: string(wire),
	})
	select {
	case msg := <-c2.sendCh:
		if string(msg) != string(rawEnv) {
			t.Fatalf("unexpected sharded payload: %s", string(msg))
		}
	case <-time.After(50 * time.Millisecond):
		t.Fatalf("expected c2 to receive sharded message")
	}

	gw.unregisterConn(c1)
	if len(gw.watchers["u_target"]) != 0 {
		t.Fatalf("expected watchers cleaned on unregister")
	}
}

func TestGatewayHeartbeatSessionValidationAndFallback(t *testing.T) {
	sc := &fakeWSSessionClient{valErr: servererrs.ErrSessionRevoked.WrapMsg("revoked")}
	// 1. Cache miss falls back to ValidateAccessToken and returns kick reason.
	rdbMiss := &stubWSRedis{mgetVals: []any{nil, nil}}
	gw := &Gateway{rdb: rdbMiss, sessionClient: sc, tokCfg: config.TokenConfig{}}
	conn := &clientConn{id: "c_miss", userID: "u1", sessionID: "s1", token: "tok1"}
	if got := gw.checkHeartbeatSession(context.Background(), conn); got == "" {
		t.Fatalf("expected cache miss + revoked fallback to trigger kick")
	}

	// 2. Access token ErrTokenExpired or transient RPC error must NOT kick idle WS connection.
	sc.valErr = errs.ErrTokenExpired.Wrap()
	if got := gw.checkHeartbeatSession(context.Background(), conn); got != "" {
		t.Fatalf("access token expiry must not kick WS heartbeat, got %q", got)
	}
	sc.valErr = errors.New("rpc timeout")
	if got := gw.checkHeartbeatSession(context.Background(), conn); got != "" {
		t.Fatalf("transient RPC outage must not kick WS heartbeat, got %q", got)
	}

	// 3. Redis session expiration kicks even before status changes.
	rdbExp := &stubWSRedis{mgetVals: []any{
		`{"uid":"u1","did":"dev1","plat":"windows","pg":"desktop","status":"active","ep":1,"expMs":1}`,
		`{"ep":1,"status":0}`,
	}}
	gwExp := &Gateway{rdb: rdbExp, sessionClient: sc, tokCfg: config.TokenConfig{}}
	if got := gwExp.checkHeartbeatSession(context.Background(), conn); got != "session_expired" {
		t.Fatalf("expected expired session heartbeat kick, got %q", got)
	}

	// 3b. Missing/zero expiry and retired legacy sessions kick on Redis fast path.
	for _, entry := range []struct {
		name string
		json string
		want string
	}{
		{"zero_exp", `{"uid":"u1","did":"dev1","plat":"windows","pg":"desktop","status":"active","ep":1,"expMs":0}`, "session_expired"},
		{"legacy_flag", `{"uid":"u1","did":"dev1","plat":"windows","pg":"desktop","legacySingleToken":true,"status":"active","ep":1,"expMs":4102444800000}`, model.RevokeReasonTokenRevoked},
		{"legacy_platform", `{"uid":"u1","did":"dev1","plat":"legacy","pg":"desktop","status":"active","ep":1,"expMs":4102444800000}`, model.RevokeReasonTokenRevoked},
		{"empty_did", `{"uid":"u1","did":"","plat":"windows","pg":"desktop","status":"active","ep":1,"expMs":4102444800000}`, model.RevokeReasonTokenRevoked},
	} {
		gwCase := &Gateway{rdb: &stubWSRedis{mgetVals: []any{entry.json, `{"ep":1,"status":0}`}}, sessionClient: sc, tokCfg: config.TokenConfig{}}
		if got := gwCase.checkHeartbeatSession(context.Background(), conn); got != entry.want {
			t.Fatalf("%s: got %q want %q", entry.name, got, entry.want)
		}
	}

	// 4. Legacy disabled account detected via Redis user epoch.
	rdbDisabled := &stubWSRedis{mgetVals: []any{nil, `{"ep":1,"status":1}`}}
	gwLeg := &Gateway{rdb: rdbDisabled, tokCfg: config.TokenConfig{}}
	if got := gwLeg.checkHeartbeatSession(context.Background(), &clientConn{id: "c_leg", userID: "u1"}); got == "" {
		t.Fatalf("expected disabled legacy connection heartbeat kick")
	}
}

func TestRegisterConnEnforcesSamePlatformGroupMutualExclusion(t *testing.T) {
	gw := NewGateway(nil, nil)
	win := &clientConn{
		id: "c_win", userID: "u1", sessionID: "sess_win", platform: "windows", platformGroup: "desktop",
		token: "t_win", sendCh: make(chan []byte, 4), closeCh: make(chan struct{}),
	}
	ohos := &clientConn{
		id: "c_ohos", userID: "u1", sessionID: "sess_ohos", platform: "harmonyos", platformGroup: "mobile",
		token: "t_ohos", sendCh: make(chan []byte, 4), closeCh: make(chan struct{}),
	}
	if stale, _ := gw.registerConn(win); len(stale) != 0 {
		t.Fatalf("unexpected stale on first desktop conn: %+v", stale)
	}
	if stale, _ := gw.registerConn(ohos); len(stale) != 0 {
		t.Fatalf("desktop and mobile must coexist: %+v", stale)
	}

	// macOS (same desktop group) must mark existing Windows connection stale.
	mac := &clientConn{
		id: "c_mac", userID: "u1", sessionID: "sess_mac", platform: "macos", platformGroup: "desktop",
		token: "t_mac", sendCh: make(chan []byte, 4), closeCh: make(chan struct{}),
	}
	staleDesktop, _ := gw.registerConn(mac)
	if len(staleDesktop) != 1 || staleDesktop[0].id != "c_win" {
		t.Fatalf("expected macos login to supersede windows WS conn, got %+v", staleDesktop)
	}
	gw.unregisterConn(win)

	// Android (same mobile group) must mark existing HarmonyOS connection stale while keeping macOS untouched.
	android := &clientConn{
		id: "c_and", userID: "u1", sessionID: "sess_and", platform: "android", platformGroup: "mobile",
		token: "t_and", sendCh: make(chan []byte, 4), closeCh: make(chan struct{}),
	}
	staleMobile, _ := gw.registerConn(android)
	if len(staleMobile) != 1 || staleMobile[0].id != "c_ohos" {
		t.Fatalf("expected android login to supersede harmonyos WS conn, got %+v", staleMobile)
	}
}

func TestGatewayBackgroundRPCCallsInjectOperationID(t *testing.T) {
	rdb := &stubWSRedis{mgetVals: []any{nil, nil}}
	sc := &fakeWSSessionClient{
		requireOpID: true,
		valErr:      servererrs.ErrSessionRevoked.WrapMsg("revoked"),
		listResp: &sessionrpc.ListUserSessionsResp{
			Sessions: []sessionrpc.SessionDTO{
				{SessionID: "s_ohos", Platform: "harmonyos", PlatformGroup: "mobile", Online: true},
				{SessionID: "s_mac", Platform: "macos", PlatformGroup: "desktop", Online: false},
			},
		},
	}
	gw := &Gateway{
		rdb:           rdb,
		eventHub:      events.NewHub(rdb),
		sessionClient: sc,
	}

	gw.notifySessionDevicesChanged("u1", "offline", "macos")
	if len(sc.listOpIDs) != 1 || !strings.HasPrefix(sc.listOpIDs[0], "ws-dev-") {
		t.Fatalf("expected non-empty ws-dev operationID on ListUserSessions, got %+v", sc.listOpIDs)
	}
	wantCh := events.UserShardPubSubChannel(events.UserShardIndex("u1"))
	if rdb.publishedCh != wantCh || !strings.Contains(rdb.publishedRaw, events.TypeSessionDevicesChanged) {
		t.Fatalf("expected session.devices_changed published to %s, got ch=%q raw=%q", wantCh, rdb.publishedCh, rdb.publishedRaw)
	}

	// Simulate caller passing context.Background() (no operationID): checkHeartbeatSession must still inject one.
	conn := &clientConn{id: "c_hb", userID: "u1", sessionID: "s1", token: "tok1"}
	if got := gw.checkHeartbeatSession(context.Background(), conn); got == "" {
		t.Fatalf("expected revoked session kick even when caller ctx lacked operationID")
	}
	if len(sc.valOpIDs) != 1 || !strings.HasPrefix(sc.valOpIDs[0], "ws-hb-") {
		t.Fatalf("expected non-empty ws-hb operationID on ValidateAccessToken, got %+v", sc.valOpIDs)
	}

	bgCtx, cancel := backgroundRPCCtx("ws-hb", time.Second)
	defer cancel()
	if opID, _ := bgCtx.Value(constant.OperationID).(string); !strings.HasPrefix(opID, "ws-hb-") {
		t.Fatalf("expected backgroundRPCCtx to populate operationID, got %q", opID)
	}
}

func TestSessionContractRejectedBeforeFanout(t *testing.T) {
	c := &clientConn{id: "socket", sessionID: "s", sendCh: make(chan []byte, 8), closeCh: make(chan struct{})}
	gw := &Gateway{conns: map[string]map[string]*clientConn{"u": {"socket": c}}}
	for _, raw := range []string{
		`{"type":"session.kicked","major":2,"minor":0,"capabilities":["allSessions"],"requiredCapabilities":["allSessions"],"payload":{"reason":"logout"}}`,
		`{"type":"session.kicked","major":1,"minor":0,"capabilities":["future"],"requiredCapabilities":["future"],"payload":{"reason":"logout"}}`,
		`{"type":"session.kicked","payload":{"reason":"logout","targetSessionIDs":[]}}`,
		`{"type":"session.kicked","payload":{"reason":"logout","targetSessionIDs":null}}`,
		`{"type":"session.kicked","payload":{"reason":"logout","keepSessionID":""}}`,
		`{"type":"session.kicked","payload":{"reason":"logout","targetSessionIDs":["s"],"keepSessionID":"s"}}`,
		`{"type":"session.kicked","payload":{"reason":"logout","targetSessionIDs":["s"],"targetSessionIDs":[]}}`,
		`{"type":"session.kicked","payload":{"reason":"logout","futureScope":"one"}}`,
		`{"type":"session.devices_changed","major":2,"payload":{"activeSessions":[]}}`,
		`{"type":"session.unknown","payload":{}}`,
	} {
		gw.deliverToUser("u", []byte(raw))
		if len(c.sendCh) != 0 {
			t.Fatal("invalid session event reached client")
		}
	}
	select {
	case <-c.closeCh:
		t.Fatal("invalid event closed socket")
	case <-time.After(200 * time.Millisecond):
	}
	gw.deliverToUser("u", []byte(`{"type":"session.kicked","major":1,"minor":9,"capabilities":["targetSessionIDs","future"],"requiredCapabilities":["targetSessionIDs"],"payload":{"reason":"logout","targetSessionIDs":["s"]}}`))
	select {
	case raw := <-c.sendCh:
		if strings.Contains(string(raw), "targetSessionIDs") || !strings.Contains(string(raw), `"major":1`) {
			t.Fatal("notice not sanitized/versioned")
		}
	default:
		t.Fatal("compatible newer minor dropped")
	}
}
