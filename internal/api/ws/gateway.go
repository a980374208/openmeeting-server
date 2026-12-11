package ws

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	apiMw "github.com/openimsdk/openmeeting-server/internal/api/mw"
	"github.com/openimsdk/openmeeting-server/pkg/callrpc"
	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	redisCache "github.com/openimsdk/openmeeting-server/pkg/common/storage/cache/redis"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/events"
	"github.com/openimsdk/openmeeting-server/pkg/sessionrpc"
	"github.com/openimsdk/protocol/constant"
	"github.com/openimsdk/tools/log"
	goredis "github.com/redis/go-redis/v9"
)

const (
	maxViewportWatch   = 200
	maxFixedWatch      = 500
	presenceBatchTick  = 200 * time.Millisecond
	writeWait          = 10 * time.Second
	pongWait           = 55 * time.Second
	closeCodeKicked    = 4001
	maxInboundMsgBytes = 64 * 1024
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

type clientFrame struct {
	Type         string   `json:"type"`
	ManualStatus string   `json:"manualStatus,omitempty"`
	FixedUserIDs []string `json:"fixedUserIDs,omitempty"`
	UserIDs      []string `json:"userIDs,omitempty"`
}

type clientConn struct {
	id            string
	userID        string
	token         string
	sessionID     string
	deviceID      string
	platform      string
	platformGroup string
	pingCount     int
	ws            *websocket.Conn
	sendCh        chan []byte
	closeCh       chan struct{}
	closeOne      sync.Once

	watchMu       sync.RWMutex
	fixedWatch    map[string]struct{}
	viewportWatch map[string]struct{}

	// indexedWatches mirrors the targets registered for this conn in Gateway.watchers.
	// Guarded exclusively by Gateway.mu (never acquire watchMu under Gateway.mu).
	indexedWatches map[string]struct{}

	presMu      sync.Mutex
	pendingPres map[string]events.PresenceRecord
	manualState string
}

func (c *clientConn) closeSignal() {
	c.closeOne.Do(func() { close(c.closeCh) })
}

func (c *clientConn) isWatching(targetUserID string) bool {
	if targetUserID == c.userID {
		return true
	}
	c.watchMu.RLock()
	defer c.watchMu.RUnlock()
	if _, ok := c.fixedWatch[targetUserID]; ok {
		return true
	}
	_, ok := c.viewportWatch[targetUserID]
	return ok
}

func (c *clientConn) queuePresence(rec events.PresenceRecord) {
	c.presMu.Lock()
	if c.pendingPres == nil {
		c.pendingPres = make(map[string]events.PresenceRecord)
	}
	c.pendingPres[rec.UserID] = rec
	c.presMu.Unlock()
}

func (c *clientConn) drainPresence() []events.PresenceRecord {
	c.presMu.Lock()
	defer c.presMu.Unlock()
	if len(c.pendingPres) == 0 {
		return nil
	}
	out := make([]events.PresenceRecord, 0, len(c.pendingPres))
	for _, r := range c.pendingPres {
		out = append(out, r)
	}
	c.pendingPres = make(map[string]events.PresenceRecord)
	return out
}

func (c *clientConn) enqueue(raw []byte) {
	select {
	case c.sendCh <- raw:
	default:
		// Slow consumer: close cleanly instead of silently dropping events so client reconnects via since_seq.
		log.ZWarn(context.Background(), "ws slow consumer send buffer full; closing connection", nil, "userID", c.userID, "connID", c.id)
		c.closeSignal()
	}
}

type Gateway struct {
	gatewayID     string
	rdb           goredis.UniversalClient
	eventHub      *events.Hub
	callClient    callrpc.CallSignalingServiceClient
	sessionClient sessionrpc.SessionAuthServiceClient
	tokCfg        config.TokenConfig
	ctx           context.Context
	cancel        context.CancelFunc

	subReady     chan struct{}
	subReadyOnce sync.Once

	mu       sync.RWMutex
	conns    map[string]map[string]*clientConn // userID -> connID -> conn
	watchers map[string]map[*clientConn]struct{}
}

func NewGateway(rdb goredis.UniversalClient, callClient callrpc.CallSignalingServiceClient) *Gateway {
	return NewGatewayWithSession(rdb, callClient, nil, config.TokenConfig{})
}

func NewGatewayWithSession(
	rdb goredis.UniversalClient,
	callClient callrpc.CallSignalingServiceClient,
	sessionClient sessionrpc.SessionAuthServiceClient,
	tokCfg config.TokenConfig,
) *Gateway {
	ctx, cancel := context.WithCancel(context.Background())
	var subReady chan struct{}
	if rdb != nil {
		subReady = make(chan struct{})
	}
	gw := &Gateway{
		gatewayID:     "gw_" + uuid.New().String()[:8],
		rdb:           rdb,
		eventHub:      events.NewHub(rdb),
		callClient:    callClient,
		sessionClient: sessionClient,
		tokCfg:        tokCfg,
		ctx:           ctx,
		cancel:        cancel,
		subReady:      subReady,
		conns:         make(map[string]map[string]*clientConn),
		watchers:      make(map[string]map[*clientConn]struct{}),
	}
	if rdb != nil {
		go gw.runGlobalPubSub()
	}
	return gw
}

func (g *Gateway) markSubReady() {
	g.subReadyOnce.Do(func() {
		if g.subReady != nil {
			close(g.subReady)
		}
	})
}

func (g *Gateway) baseCtx() context.Context {
	if g.ctx != nil {
		return g.ctx
	}
	return context.Background()
}

func (g *Gateway) Close() {
	if g.cancel != nil {
		g.cancel()
	}
	g.markSubReady()
	g.mu.Lock()
	var active []*clientConn
	for _, userConns := range g.conns {
		for _, conn := range userConns {
			active = append(active, conn)
			conn.indexedWatches = nil
		}
	}
	g.conns = make(map[string]map[string]*clientConn)
	g.watchers = make(map[string]map[*clientConn]struct{})
	g.mu.Unlock()
	for _, conn := range active {
		conn.closeSignal()
		if conn.ws != nil {
			_ = conn.ws.Close()
		}
	}
}

func (g *Gateway) handlePubSubMessage(msg *goredis.Message) {
	if msg == nil {
		return
	}
	switch {
	case msg.Channel == events.PresencePubSubChannel():
		var rec events.PresenceRecord
		if err := json.Unmarshal([]byte(msg.Payload), &rec); err != nil {
			return
		}
		g.fanoutPresence(rec)
	case msg.Channel == events.OrgBroadcastPubSubChannel():
		g.broadcastRaw([]byte(msg.Payload))
	case strings.HasPrefix(msg.Channel, events.UserShardChannelPrefix):
		if uid, rawEnv, ok := events.ParseShardedUserEvent([]byte(msg.Payload)); ok {
			g.deliverToUser(uid, rawEnv)
		}
	}
}

func (g *Gateway) runGlobalPubSub() {
	defer g.markSubReady()
	ctx := g.baseCtx()
	channels := make([]string, 0, 2+events.UserPubSubShards)
	channels = append(channels, events.PresencePubSubChannel(), events.OrgBroadcastPubSubChannel())
	channels = append(channels, events.UserShardPubSubChannels()...)

	backoff := 200 * time.Millisecond
	for ctx.Err() == nil {
		sub := g.rdb.Subscribe(ctx, channels...)
		deadline := time.Now().Add(2 * time.Second)
		confirmed := 0
		for confirmed < len(channels) {
			rem := time.Until(deadline)
			if rem <= 0 {
				break
			}
			msg, err := sub.ReceiveTimeout(ctx, rem)
			if err != nil {
				break
			}
			switch m := msg.(type) {
			case *goredis.Subscription:
				confirmed = m.Count
			case *goredis.Message:
				g.handlePubSubMessage(m)
			}
		}
		g.markSubReady()

		ch := sub.Channel()
		for {
			select {
			case <-ctx.Done():
				_ = sub.Close()
				return
			case msg, ok := <-ch:
				if !ok {
					goto reconnect
				}
				backoff = 200 * time.Millisecond
				g.handlePubSubMessage(msg)
			}
		}
	reconnect:
		_ = sub.Close()
		if ctx.Err() != nil {
			return
		}
		log.ZWarn(ctx, "ws global redis pubsub disconnected; reconnecting", nil, "backoff", backoff.String())
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > 5*time.Second {
			backoff = 5 * time.Second
		}
	}
}

func (g *Gateway) fanoutPresence(rec events.PresenceRecord) {
	g.mu.RLock()
	targets := g.watchers[rec.UserID]
	for conn := range targets {
		conn.queuePresence(rec)
	}
	g.mu.RUnlock()
}

func (g *Gateway) broadcastRaw(raw []byte) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	for _, userConns := range g.conns {
		for _, conn := range userConns {
			conn.enqueue(raw)
		}
	}
}

func shouldDeliverSessionKick(c *clientConn, kick events.SessionKickedPayload) bool {
	if len(kick.TargetSessionIDs) > 0 {
		for _, tid := range kick.TargetSessionIDs {
			if tid != "" && c.sessionID == tid {
				return true
			}
		}
		if kick.KeepToken != "" && c.sessionID == "" && c.token != kick.KeepToken {
			return true
		}
		return false
	}
	if kick.KeepSessionID != "" {
		return c.sessionID != kick.KeepSessionID
	}
	if kick.KeepToken != "" {
		isLegacy := c.sessionID == "" || c.platformGroup == model.PlatformGroupLegacy
		return isLegacy && c.token != kick.KeepToken
	}
	return true
}

func (g *Gateway) closeWithKick(target *clientConn, reason string) {
	if target == nil {
		return
	}
	if reason == "" {
		reason = model.RevokeReasonDuplicatedLogin
	}
	if target.ws != nil {
		_ = target.ws.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(closeCodeKicked, reason),
			time.Now().Add(2*time.Second),
		)
	}
	target.closeSignal()
	if target.ws != nil {
		_ = target.ws.Close()
	}
}

func (g *Gateway) deliverToUser(userID string, raw []byte) {
	var env events.Envelope
	_ = json.Unmarshal(raw, &env)

	var kickPayload events.SessionKickedPayload
	isKick := env.Type == events.TypeSessionKicked
	outboundRaw := raw
	kickReason := model.RevokeReasonDuplicatedLogin
	if isKick {
		_ = json.Unmarshal(env.Payload, &kickPayload)
		if kickPayload.Reason != "" {
			kickReason = kickPayload.Reason
		}
		// Never leak keepToken or targeting metadata to kicked clients.
		sanitizedPayload, _ := json.Marshal(map[string]string{"reason": kickReason})
		ts := env.TimestampMs
		if ts == 0 {
			ts = time.Now().UnixMilli()
		}
		if clean, err := json.Marshal(events.Envelope{
			Type:        events.TypeSessionKicked,
			TimestampMs: ts,
			Payload:     sanitizedPayload,
		}); err == nil {
			outboundRaw = clean
		}
	}

	g.mu.RLock()
	userConns := make([]*clientConn, 0, len(g.conns[userID]))
	for _, c := range g.conns[userID] {
		userConns = append(userConns, c)
	}
	g.mu.RUnlock()

	for _, c := range userConns {
		if isKick && !shouldDeliverSessionKick(c, kickPayload) {
			continue
		}
		c.enqueue(outboundRaw)
		if isKick {
			go func(target *clientConn, reason string) {
				time.Sleep(150 * time.Millisecond)
				g.closeWithKick(target, reason)
			}(c, kickReason)
		}
	}
}

func (g *Gateway) addWatcherLocked(targetUserID string, conn *clientConn) {
	if targetUserID == "" {
		return
	}
	if g.watchers == nil {
		g.watchers = make(map[string]map[*clientConn]struct{})
	}
	set := g.watchers[targetUserID]
	if set == nil {
		set = make(map[*clientConn]struct{})
		g.watchers[targetUserID] = set
	}
	set[conn] = struct{}{}
}

func (g *Gateway) removeWatcherLocked(targetUserID string, conn *clientConn) {
	if set, ok := g.watchers[targetUserID]; ok {
		delete(set, conn)
		if len(set) == 0 {
			delete(g.watchers, targetUserID)
		}
	}
}

func isSingleActivePlatformGroup(group string) bool {
	return group == model.PlatformGroupDesktop || group == model.PlatformGroupMobile
}

func backgroundRPCCtx(prefix string, timeout time.Duration) (context.Context, context.CancelFunc) {
	opID := prefix + "-" + uuid.New().String()[:12]
	ctx := context.WithValue(context.Background(), constant.OperationID, opID)
	return context.WithTimeout(ctx, timeout)
}

func (g *Gateway) notifySessionDevicesChanged(userID, trigger, platform string) {
	if g == nil || g.eventHub == nil || g.sessionClient == nil || userID == "" {
		return
	}
	ctx, cancel := backgroundRPCCtx("ws-dev", 3*time.Second)
	defer cancel()
	resp, err := g.sessionClient.ListUserSessions(ctx, &sessionrpc.ListUserSessionsReq{
		UserID: userID,
	})
	if err != nil {
		log.ZWarn(ctx, "ws notifySessionDevicesChanged ListUserSessions failed", err, "userID", userID, "trigger", trigger)
		return
	}
	if resp == nil {
		return
	}
	sessions := resp.Sessions
	if sessions == nil {
		sessions = []sessionrpc.SessionDTO{}
	}
	_ = g.eventHub.PublishSessionDevicesChanged(ctx, userID, map[string]any{
		"activeSessions":  sessions,
		"trigger":         trigger,
		"changedPlatform": platform,
	})
}

func (g *Gateway) registerConn(conn *clientConn) ([]*clientConn, <-chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.conns == nil {
		g.conns = make(map[string]map[string]*clientConn)
	}
	if g.conns[conn.userID] == nil {
		g.conns[conn.userID] = make(map[string]*clientConn)
	}
	// Multi-platform coexistence: supersede sockets sharing the same sessionID
	// (or unnamed legacy connections), and also kick stale WebSockets in the same
	// single-active platform group (desktop/mobile) as defense-in-depth.
	var stale []*clientConn
	for _, existing := range g.conns[conn.userID] {
		if existing.id == conn.id {
			continue
		}
		sameSession := (conn.sessionID != "" && existing.sessionID == conn.sessionID) ||
			(conn.sessionID == "" && existing.sessionID == "")
		sameExclusiveGroup := conn.sessionID != "" &&
			existing.sessionID != "" &&
			existing.sessionID != conn.sessionID &&
			isSingleActivePlatformGroup(conn.platformGroup) &&
			existing.platformGroup == conn.platformGroup
		if sameSession || sameExclusiveGroup {
			stale = append(stale, existing)
		}
	}
	g.conns[conn.userID][conn.id] = conn
	conn.indexedWatches = map[string]struct{}{conn.userID: {}}
	g.addWatcherLocked(conn.userID, conn)
	return stale, g.subReady
}

func (g *Gateway) unregisterConn(conn *clientConn) {
	g.mu.Lock()
	for tid := range conn.indexedWatches {
		g.removeWatcherLocked(tid, conn)
	}
	conn.indexedWatches = nil
	if m, ok := g.conns[conn.userID]; ok {
		delete(m, conn.id)
		if len(m) == 0 {
			delete(g.conns, conn.userID)
		}
	}
	g.mu.Unlock()
	if g.eventHub != nil {
		_ = g.eventHub.ClearConnection(context.Background(), conn.userID, conn.id)
		if conn.sessionID != "" {
			go g.notifySessionDevicesChanged(conn.userID, "offline", conn.platform)
		}
	}
}

// HandleEvents handles GET /ws/events?since_seq=<int64> with token authenticated in Header.
func (g *Gateway) HandleEvents(c *gin.Context) {
	userID := strings.TrimSpace(c.GetString(constant.OpUserID))
	if userID == "" {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	userToken := strings.TrimSpace(c.GetHeader("token"))
	sinceSeq, _ := strconv.ParseInt(c.Query("since_seq"), 10, 64)

	wsConn, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		log.ZWarn(c, "ws upgrade failed", err)
		return
	}

	conn := &clientConn{
		id:            uuid.New().String()[:12],
		userID:        userID,
		token:         userToken,
		sessionID:     strings.TrimSpace(c.GetString(apiMw.CtxSessionID)),
		deviceID:      strings.TrimSpace(c.GetString(apiMw.CtxDeviceID)),
		platform:      strings.TrimSpace(c.GetString(apiMw.CtxPlatform)),
		platformGroup: strings.TrimSpace(c.GetString(apiMw.CtxPlatformGroup)),
		ws:            wsConn,
		sendCh:        make(chan []byte, 128),
		closeCh:       make(chan struct{}),
		fixedWatch:    make(map[string]struct{}),
		viewportWatch: make(map[string]struct{}),
		manualState:   events.PresenceOnline,
	}

	stale, subReady := g.registerConn(conn)
	if subReady != nil {
		select {
		case <-subReady:
		case <-time.After(2 * time.Second):
		}
	}
	for _, old := range stale {
		if conn.sessionID != "" && old.sessionID == conn.sessionID {
			// Same session replacing an older socket (e.g., silent refresh reconnect)
			// closes normally as "superseded" and never triggers 4001 logout.
			go func(target *clientConn) {
				if target.ws != nil {
					_ = target.ws.WriteControl(websocket.CloseMessage,
						websocket.FormatCloseMessage(websocket.CloseNormalClosure, "superseded"),
						time.Now().Add(time.Second))
					_ = target.ws.Close()
				}
				target.closeSignal()
			}(old)
		} else if (old.token != "" && old.token != conn.token) ||
			(conn.sessionID != "" && old.sessionID != "" && old.sessionID != conn.sessionID &&
				isSingleActivePlatformGroup(conn.platformGroup) &&
				old.platformGroup == conn.platformGroup) {
			kickRaw, _ := json.Marshal(events.Envelope{
				Type:        events.TypeSessionKicked,
				TimestampMs: time.Now().UnixMilli(),
				Payload:     json.RawMessage(`{"reason":"duplicated_login"}`),
			})
			old.enqueue(kickRaw)
			go func(target *clientConn) {
				time.Sleep(100 * time.Millisecond)
				g.closeWithKick(target, model.RevokeReasonDuplicatedLogin)
			}(old)
		} else {
			go func(target *clientConn) {
				if target.ws != nil {
					_ = target.ws.WriteControl(websocket.CloseMessage,
						websocket.FormatCloseMessage(websocket.CloseNormalClosure, "superseded"),
						time.Now().Add(time.Second))
					_ = target.ws.Close()
				}
				target.closeSignal()
			}(old)
		}
	}

	opID := strings.TrimSpace(c.GetString(constant.OperationID))
	if opID == "" {
		opID = "ws-" + conn.id
	}
	ctx := context.WithValue(context.Background(), constant.OperationID, opID)
	selfPres, _ := g.eventHub.SetConnectionOnlineWithSession(ctx, userID, conn.id, g.gatewayID, conn.sessionID, events.PresenceOnline)
	missed, latestSeq, resetRequired, _ := g.eventHub.ListSince(ctx, userID, sinceSeq)

	var activeCall *callrpc.CallSessionDTO
	if g.callClient != nil {
		if resp, err := g.callClient.GetActiveIncomingCall(ctx, &callrpc.GetActiveIncomingCallReq{UserID: userID}); err == nil && resp != nil {
			activeCall = resp.Session
		}
	}

	var activeSessions []sessionrpc.SessionDTO
	if g.sessionClient != nil {
		if resp, err := g.sessionClient.ListUserSessions(ctx, &sessionrpc.ListUserSessionsReq{
			UserID:           userID,
			CurrentSessionID: conn.sessionID,
		}); err == nil && resp != nil {
			activeSessions = resp.Sessions
		}
	}

	helloPayloadMap := map[string]any{
		"serverTimeMs":       time.Now().UnixMilli(),
		"latestSeq":          latestSeq,
		"syncResetRequired":  resetRequired,
		"missedEvents":       missed,
		"activeIncomingCall": activeCall,
		"selfPresence":       selfPres,
	}
	if activeSessions != nil {
		helloPayloadMap["activeSessions"] = activeSessions
	}
	helloPayload, _ := json.Marshal(helloPayloadMap)
	helloEnv, _ := json.Marshal(events.Envelope{
		Type:        events.TypeHelloOK,
		Seq:         latestSeq,
		TimestampMs: time.Now().UnixMilli(),
		Payload:     helloPayload,
	})
	conn.enqueue(helloEnv)
	if conn.sessionID != "" && len(activeSessions) > 1 {
		go g.notifySessionDevicesChanged(userID, "online", conn.platform)
	}

	go g.writeLoop(conn)
	g.readLoop(conn)
}

func (g *Gateway) writeLoop(conn *clientConn) {
	ticker := time.NewTicker(presenceBatchTick)
	defer func() {
		ticker.Stop()
		_ = conn.ws.Close()
	}()
	for {
		select {
		case <-conn.closeCh:
			return
		case raw := <-conn.sendCh:
			_ = conn.ws.SetWriteDeadline(time.Now().Add(writeWait))
			if err := conn.ws.WriteMessage(websocket.TextMessage, raw); err != nil {
				conn.closeSignal()
				return
			}
		case <-ticker.C:
			batch := conn.drainPresence()
			if len(batch) == 0 {
				continue
			}
			payload, err := json.Marshal(map[string]any{"items": batch})
			if err != nil {
				continue
			}
			raw, err := json.Marshal(events.Envelope{
				Type:        events.TypePresenceChangedBatch,
				TimestampMs: time.Now().UnixMilli(),
				Payload:     payload,
			})
			if err != nil {
				continue
			}
			_ = conn.ws.SetWriteDeadline(time.Now().Add(writeWait))
			if err := conn.ws.WriteMessage(websocket.TextMessage, raw); err != nil {
				conn.closeSignal()
				return
			}
		}
	}
}

func wsKickReasonFromRPCErr(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case servererrs.ErrAccountDisabled.Is(err):
		return model.RevokeReasonAccountDisabled
	case servererrs.ErrPasswordChanged.Is(err):
		return model.RevokeReasonPasswordChanged
	case servererrs.ErrKickOffMeeting.Is(err):
		return model.RevokeReasonDuplicatedLogin
	case servererrs.ErrRefreshTokenReuse.Is(err):
		return model.RevokeReasonReuseDetected
	case servererrs.ErrSessionRevoked.Is(err):
		return model.RevokeReasonTokenRevoked
	case servererrs.ErrRefreshTokenExpired.Is(err):
		return "session_expired"
	default:
		return ""
	}
}

func (g *Gateway) checkHeartbeatSession(ctx context.Context, conn *clientConn) string {
	if g == nil || conn == nil {
		return ""
	}
	if g.rdb != nil {
		sessEntry, epochEntry, rErr := redisCache.GetSessionAndUserEpochDirect(ctx, g.rdb, conn.sessionID, conn.userID)
		if rErr == nil {
			if epochEntry != nil && epochEntry.Status == model.UserStatusDisabled {
				return model.RevokeReasonAccountDisabled
			}
			if conn.sessionID == "" {
				return ""
			}
			if sessEntry != nil {
				if sessEntry.UserID != "" && sessEntry.UserID != conn.userID {
					return model.RevokeReasonTokenRevoked
				}
				if sessEntry.Status != model.SessionStatusActive {
					if sessEntry.RevokedReason != "" {
						return sessEntry.RevokedReason
					}
					return model.RevokeReasonTokenRevoked
				}
				if epochEntry != nil && sessEntry.AuthEpoch != epochEntry.AuthEpoch {
					return model.RevokeReasonPasswordChanged
				}
				if sessEntry.ExpiresAtMs > 0 && time.Now().UnixMilli() > sessEntry.ExpiresAtMs {
					return "session_expired"
				}
				return ""
			}
		}
	}
	if conn.sessionID != "" && g.sessionClient != nil && conn.token != "" {
		rpcCtx := ctx
		if opID, _ := rpcCtx.Value(constant.OperationID).(string); strings.TrimSpace(opID) == "" {
			rpcCtx = context.WithValue(rpcCtx, constant.OperationID, "ws-hb-"+uuid.New().String()[:12])
		}
		_, valErr := g.sessionClient.ValidateAccessToken(rpcCtx, &sessionrpc.ValidateAccessTokenReq{Token: conn.token})
		return wsKickReasonFromRPCErr(valErr)
	}
	return ""
}

func (g *Gateway) readLoop(conn *clientConn) {
	defer func() {
		conn.closeSignal()
		g.unregisterConn(conn)
		_ = conn.ws.Close()
	}()
	conn.ws.SetReadLimit(maxInboundMsgBytes)
	_ = conn.ws.SetReadDeadline(time.Now().Add(pongWait))
	conn.ws.SetPongHandler(func(string) error {
		_ = conn.ws.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})
	for {
		_, data, err := conn.ws.ReadMessage()
		if err != nil {
			return
		}
		_ = conn.ws.SetReadDeadline(time.Now().Add(pongWait))
		var frame clientFrame
		if err := json.Unmarshal(data, &frame); err != nil {
			continue
		}
		switch frame.Type {
		case "ping":
			if frame.ManualStatus != "" {
				conn.manualState = frame.ManualStatus
			}
			conn.pingCount++
			if conn.pingCount%3 == 0 && (g.rdb != nil || g.sessionClient != nil) {
				checkCtx, cancel := backgroundRPCCtx("ws-hb", time.Second)
				kickReason := g.checkHeartbeatSession(checkCtx, conn)
				cancel()
				if kickReason != "" {
					sanitizedPayload, _ := json.Marshal(map[string]string{"reason": kickReason})
					kickEnv, _ := json.Marshal(events.Envelope{
						Type:        events.TypeSessionKicked,
						TimestampMs: time.Now().UnixMilli(),
						Payload:     sanitizedPayload,
					})
					conn.enqueue(kickEnv)
					time.Sleep(80 * time.Millisecond)
					g.closeWithKick(conn, kickReason)
					return
				}
			}
			rec, _, _ := g.eventHub.RefreshConnectionWithSession(context.Background(), conn.userID, conn.id, conn.sessionID, conn.manualState)
			payload, _ := json.Marshal(map[string]any{
				"serverTimeMs": time.Now().UnixMilli(),
				"selfPresence": rec,
			})
			pongRaw, _ := json.Marshal(events.Envelope{
				Type:        events.TypePong,
				TimestampMs: time.Now().UnixMilli(),
				Payload:     payload,
			})
			conn.enqueue(pongRaw)
		case "presence.watch":
			g.handlePresenceWatch(conn, frame)
		}
	}
}

func (g *Gateway) handlePresenceWatch(conn *clientConn, frame clientFrame) {
	var queryIDs []string
	conn.watchMu.Lock()
	if frame.FixedUserIDs != nil {
		conn.fixedWatch = make(map[string]struct{}, len(frame.FixedUserIDs))
		for _, id := range frame.FixedUserIDs {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			conn.fixedWatch[id] = struct{}{}
			queryIDs = append(queryIDs, id)
			if len(conn.fixedWatch) >= maxFixedWatch {
				break
			}
		}
	}
	if frame.UserIDs != nil {
		conn.viewportWatch = make(map[string]struct{}, len(frame.UserIDs))
		for _, id := range frame.UserIDs {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			conn.viewportWatch[id] = struct{}{}
			queryIDs = append(queryIDs, id)
			if len(conn.viewportWatch) >= maxViewportWatch {
				break
			}
		}
	}
	desired := make(map[string]struct{}, 1+len(conn.fixedWatch)+len(conn.viewportWatch))
	if conn.userID != "" {
		desired[conn.userID] = struct{}{}
	}
	for id := range conn.fixedWatch {
		desired[id] = struct{}{}
	}
	for id := range conn.viewportWatch {
		desired[id] = struct{}{}
	}
	conn.watchMu.Unlock()

	g.mu.Lock()
	if g.conns[conn.userID][conn.id] == conn {
		for oldID := range conn.indexedWatches {
			if _, keep := desired[oldID]; !keep {
				g.removeWatcherLocked(oldID, conn)
			}
		}
		for newID := range desired {
			if _, have := conn.indexedWatches[newID]; !have {
				g.addWatcherLocked(newID, conn)
			}
		}
		conn.indexedWatches = desired
	}
	g.mu.Unlock()

	if len(queryIDs) > 0 && g.eventHub != nil {
		batch, err := g.eventHub.GetPresenceBatch(context.Background(), queryIDs)
		if err == nil {
			for _, rec := range batch {
				conn.queuePresence(rec)
			}
		}
	}
}
