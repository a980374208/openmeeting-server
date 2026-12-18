package events

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	goredis "github.com/redis/go-redis/v9"
)

type stubEventsRedis struct {
	goredis.UniversalClient
	lastEvalKeys []string
	lastEvalArgs []any
	publishedCh  string
	publishedRaw string
}

func (s *stubEventsRedis) EvalSha(_ context.Context, _ string, keys []string, args ...any) *goredis.Cmd {
	s.lastEvalKeys = append([]string(nil), keys...)
	s.lastEvalArgs = append([]any(nil), args...)
	return goredis.NewCmdResult(int64(7), nil)
}

func (s *stubEventsRedis) Publish(_ context.Context, channel string, message any) *goredis.IntCmd {
	s.publishedCh = channel
	switch v := message.(type) {
	case []byte:
		s.publishedRaw = string(v)
	case string:
		s.publishedRaw = v
	}
	return goredis.NewIntResult(1, nil)
}

func TestUserShardRoutingAndEnvelopeRoundTrip(t *testing.T) {
	channels := UserShardPubSubChannels()
	if len(channels) != UserPubSubShards {
		t.Fatalf("expected %d shard channels, got %d", UserPubSubShards, len(channels))
	}
	idx := UserShardIndex("10001")
	if idx < 0 || idx >= UserPubSubShards {
		t.Fatalf("shard index out of range: %d", idx)
	}
	if UserShardIndex("10001") != idx {
		t.Fatalf("expected deterministic shard index for user 10001")
	}
	ch := UserShardPubSubChannel(idx)
	if !strings.HasPrefix(ch, UserShardChannelPrefix) {
		t.Fatalf("unexpected channel prefix: %s", ch)
	}

	rawEnv := []byte(`{"type":"meeting.invited","seq":3,"timestampMs":1700000000000,"payload":{"meetingID":"m1"}}`)
	wire, err := MarshalShardedUserEvent("10001", rawEnv)
	if err != nil {
		t.Fatalf("MarshalShardedUserEvent failed: %v", err)
	}
	uid, gotEnv, ok := ParseShardedUserEvent(wire)
	if !ok || uid != "10001" || string(gotEnv) != string(rawEnv) {
		t.Fatalf("ParseShardedUserEvent mismatch: ok=%v uid=%q env=%s", ok, uid, string(gotEnv))
	}
	if _, _, ok := ParseShardedUserEvent([]byte(`{"userID":"","envelope":{}}`)); ok {
		t.Fatalf("expected empty userID to fail ParseShardedUserEvent")
	}
}

func TestHubPublishDurableAndEphemeralUseAtomicScriptAndShard(t *testing.T) {
	rdb := &stubEventsRedis{}
	hub := NewHub(rdb)

	seq, err := hub.PublishDurableEvent(context.Background(), "u_alice", TypeMeetingInvited, map[string]string{"meetingID": "m_9"})
	if err != nil {
		t.Fatalf("PublishDurableEvent failed: %v", err)
	}
	if seq != 7 {
		t.Fatalf("expected seq=7 from atomic script, got %d", seq)
	}
	if len(rdb.lastEvalKeys) != 2 || rdb.lastEvalKeys[0] != "om:evt:seq:u_alice" || rdb.lastEvalKeys[1] != "om:evt:inbox:u_alice" {
		t.Fatalf("unexpected lua script keys: %v", rdb.lastEvalKeys)
	}
	if len(rdb.lastEvalArgs) != 7 || rdb.lastEvalArgs[6] != UserShardPubSubChannel(UserShardIndex("u_alice")) {
		t.Fatalf("expected sharded channel arg, got %v", rdb.lastEvalArgs)
	}

	if err := hub.PublishEphemeralEvent(context.Background(), "u_alice", TypeCallIncoming, map[string]string{"callID": "c1"}); err != nil {
		t.Fatalf("PublishEphemeralEvent failed: %v", err)
	}
	wantCh := UserShardPubSubChannel(UserShardIndex("u_alice"))
	if rdb.publishedCh != wantCh {
		t.Fatalf("published to %q, want %q", rdb.publishedCh, wantCh)
	}
	uid, envRaw, ok := ParseShardedUserEvent([]byte(rdb.publishedRaw))
	if !ok || uid != "u_alice" {
		t.Fatalf("unexpected sharded ephemeral message: ok=%v uid=%q raw=%s", ok, uid, rdb.publishedRaw)
	}
	var env Envelope
	if err := json.Unmarshal(envRaw, &env); err != nil || env.Type != TypeCallIncoming {
		t.Fatalf("unexpected envelope inside sharded ephemeral message: %v %+v", err, env)
	}
}

func TestSessionEventWriterAndReader(t *testing.T) {
	ctx := context.Background()
	rdb := &stubEventsRedis{}
	hub := NewHub(rdb)
	read := func() []byte {
		t.Helper()
		uid, raw, ok := ParseShardedUserEvent([]byte(rdb.publishedRaw))
		if !ok || uid != "u" {
			t.Fatal("invalid routing")
		}
		var f sessionFrame
		if err := json.Unmarshal(raw, &f); err != nil || f.Major != 1 || f.Minor != 0 || f.Required == nil || f.Capabilities == nil {
			t.Fatal("missing session contract")
		}
		return raw
	}
	for _, tc := range []struct {
		exclude string
		ids     []string
		scope   string
	}{
		{"", nil, all}, {"keep", nil, keep}, {"keep", []string{"s"}, target}, {"", []string{"s"}, target},
	} {
		if err := hub.PublishSessionKickedTargets(ctx, "u", "logout", tc.exclude, tc.ids); err != nil {
			t.Fatal(err)
		}
		raw := read()
		k, err := DecodeSessionEvent(raw)
		if err != nil || kickScope(k) != tc.scope || k.KeepSessionID != tc.exclude {
			t.Fatal("changed scope")
		}
		var old Envelope
		if json.Unmarshal(raw, &old) != nil || old.Type != TypeSessionKicked {
			t.Fatal("old reader incompatible")
		}
		var previous SessionKickedPayload
		if json.Unmarshal(old.Payload, &previous) != nil || kickScope(previous) != tc.scope {
			t.Fatal("legacy scope mismatch")
		}
	}
	if err := hub.PublishSessionKickedTargets(ctx, "u", "logout", "", []string{}); err == nil {
		t.Fatal("empty target broadcast")
	}
	if err := hub.PublishSessionDevicesChanged(ctx, "u", map[string]any{"activeSessions": []string{}, "trigger": "login"}); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeSessionEvent(read()); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeSessionEvent(KickNotice("logout", 1)); err == nil {
		t.Fatal("socket notice accepted as broadcast")
	}
	for _, raw := range []string{
		`{"type":"session.devices_changed","payload":{"activeSessions":[],"trigger":"login"}}`,
		`{"type":"session.kicked","payload":{"reason":"logout"}}`,
		`{"type":"session.devices_changed","major":1,"minor":2,"capabilities":["future"],"requiredCapabilities":[],"payload":{"activeSessions":[],"extra":true}}`,
	} {
		if _, err := DecodeSessionEvent([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	for _, raw := range []string{
		`{"type":"session.kicked","major":1,"minor":0,"capabilities":["targetSessionIDs"],"requiredCapabilities":["targetSessionIDs"],"payload":{"reason":"logout"}}`,
		`{"type":"session.kicked","major":1,"minor":null,"capabilities":["allSessions"],"requiredCapabilities":["allSessions"],"payload":{"reason":"logout"}}`,
		`{"type":"session.kicked","major":1,"minor":0,"capabilities":[],"requiredCapabilities":["allSessions"],"payload":{"reason":"logout"}}`,
		`{"type":"session.kicked","major":1,"major":2,"payload":{"reason":"logout"}}`,
		`{"type":"session.devices_changed","major":1,"minor":0,"capabilities":[],"requiredCapabilities":null,"payload":{"activeSessions":[]}}`,
		`{"type":"session.devices_changed","payload":{"activeSessions":[],"future":true}}`,
		`{"type":"session.devices_changed","payload":{"activeSessions":[null]}}`,
	} {
		if _, err := DecodeSessionEvent([]byte(raw)); err == nil {
			t.Fatal("invalid contract accepted")
		}
	}
}

func TestPublishSessionKickedTargetsSelfRevokeAndCrossDevice(t *testing.T) {
	ctx := context.Background()
	rdb := &stubEventsRedis{}
	hub := NewHub(rdb)

	// Self-revoke MUST NOT set KeepSessionID == targetSessionID, otherwise DecodeSessionEvent rejects overlap.
	if err := hub.PublishSessionKickedTargets(ctx, "u1", "token_revoked", "s_self", []string{"s_self"}); err == nil {
		t.Fatal("expected PublishSessionKickedTargets to reject overlapping keepSessionID and targetSessionID")
	}

	for _, tc := range []struct {
		name     string
		targetID string
	}{
		{name: "self_revoke", targetID: "s_self"},
		{name: "cross_device_revoke", targetID: "s_other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rdb.publishedRaw = ""
			if err := hub.PublishSessionKickedTargets(ctx, "u1", "token_revoked", "", []string{tc.targetID}); err != nil {
				t.Fatalf("PublishSessionKickedTargets failed: %v", err)
			}
			uid, raw, ok := ParseShardedUserEvent([]byte(rdb.publishedRaw))
			if !ok || uid != "u1" {
				t.Fatalf("unexpected sharded event: ok=%v uid=%q raw=%s", ok, uid, rdb.publishedRaw)
			}
			k, err := DecodeSessionEvent(raw)
			if err != nil {
				t.Fatalf("DecodeSessionEvent failed: %v", err)
			}
			if k.KeepSessionID != "" || len(k.TargetSessionIDs) != 1 || k.TargetSessionIDs[0] != tc.targetID {
				t.Fatalf("unexpected decoded payload: %+v", k)
			}
		})
	}
}
