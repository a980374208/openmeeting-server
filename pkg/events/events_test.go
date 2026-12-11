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
