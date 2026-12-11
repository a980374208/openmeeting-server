package meeting

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	lklivekit "github.com/livekit/protocol/livekit"
	"github.com/openimsdk/openmeeting-server/pkg/callrpc"
	"github.com/openimsdk/openmeeting-server/pkg/common/constant"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/rpcclient"
	sysConstant "github.com/openimsdk/protocol/constant"
	pbmeeting "github.com/openimsdk/protocol/openmeeting/meeting"
	pbuser "github.com/openimsdk/protocol/openmeeting/user"
	redis "github.com/redis/go-redis/v9"
	"google.golang.org/grpc/metadata"
)

func TestCallSignalingRedisCluster(t *testing.T) {
	addrs := os.Getenv("OM_TEST_CALL_REDIS_CLUSTER")
	if addrs == "" {
		t.Skip("requires a disposable Redis Cluster")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	rdb := redis.NewClusterClient(&redis.ClusterOptions{Addrs: strings.Split(addrs, ",")})
	t.Cleanup(func() { _ = rdb.Close() })
	slots, err := rdb.ClusterSlots(ctx).Result()
	if err != nil || len(slots) < 3 {
		t.Fatalf("expected a Redis Cluster with at least three slot ranges: %v", err)
	}
	if err := rdb.Eval(ctx, "return 1", []string{"om:call:active:alice", "om:call:session:before"}).Err(); err == nil || !strings.Contains(err.Error(), "CROSSSLOT") {
		t.Fatalf("old key layout should reproduce CROSSSLOT: %v", err)
	}

	store := &fakeCallMeetingStorage{meetings: map[string]*model.MeetingInfo{
		"existing": {MeetingID: "existing", Status: constant.InProgress},
	}}
	rtcFake := &clusterCallRtc{}
	s := &meetingServer{rdb: rdb, meetingRtc: rtcFake, meetingStorageHandler: store,
		userRpc: rpcclient.NewUser(&fakeCallUserFinder{users: map[string]*pbuser.UserInfo{
			"alice": {UserID: "alice"}, "bob": {UserID: "bob"},
		}})}
	start := func(t *testing.T, req callrpc.StartCallReq) string {
		t.Helper()
		res, err := s.StartCall(metadata.NewIncomingContext(ctx, metadata.Pairs("cohavora-session-id", "alice-session")), &req)
		if err != nil {
			t.Fatal(err)
		}
		return res.Session.CallID
	}
	caller := metadata.NewIncomingContext(ctx, metadata.Pairs("cohavora-session-id", "alice-session"))
	callee := metadata.NewIncomingContext(ctx, metadata.Pairs("cohavora-session-id", "bob-session"))
	assertCancelled := func(t *testing.T, id string) {
		t.Helper()
		call, err := s.getCallSession(ctx, id)
		if err != nil || call.State != callrpc.CallStateCancelled {
			t.Fatalf("expected cancelled call, got %+v: %v", call, err)
		}
	}

	t.Run("direct_busy_release_and_compensation", func(t *testing.T) {
		req := callrpc.StartCallReq{CallerUserID: "alice", CalleeUserID: "bob"}
		id := start(t, req)
		if _, err := s.StartCall(ctx, &callrpc.StartCallReq{CallerUserID: "bob", CalleeUserID: "alice"}); !servererrs.ErrCallBusy.Is(err) {
			t.Fatalf("crossed calls must respect busy locks: %v", err)
		}
		rtcFake.joinTokenErr = errors.New("callee token unavailable")
		if resp, err := s.AcceptCall(callee, &callrpc.AcceptCallReq{CallID: id, CalleeUserID: "bob"}); err == nil || resp != nil {
			t.Fatalf("expected failed acceptance without a ticket: %v", err)
		}
		assertCancelled(t, id)
		if len(rtcFake.closedRooms) != 1 || store.meetings[rtcFake.closedRooms[0]].Status != constant.Completed {
			t.Fatalf("new direct meeting not cleaned up: %v", rtcFake.closedRooms)
		}
		newID := start(t, req)
		if _, err := s.CancelCall(caller, &callrpc.CancelCallReq{CallID: newID, CallerUserID: "alice"}); err != nil {
			t.Fatal(err)
		}
		assertCancelled(t, newID)
		rtcFake.joinTokenErr = nil
	})

	t.Run("encrypted_invite_watch_and_atomic_ticket_gate", func(t *testing.T) {
		// These opaque values exercise the server relay and session binding.
		proof := base64.StdEncoding.EncodeToString(make([]byte, 32))
		rtcFake.participants = []*lklivekit.ParticipantInfo{{Identity: "alice"}}
		req := callrpc.StartCallReq{CallerUserID: "alice", CalleeUserID: "bob", Mode: callrpc.CallModeMeetingInvite,
			MeetingID: "existing", KeyRoomSID: "RM_existing", E2EERequired: true, KeyOffer: proof}
		id := start(t, req)
		accept := &callrpc.AcceptCallReq{CallID: id, CalleeUserID: "bob"}
		active, err := s.GetActiveIncomingCall(ctx, &callrpc.GetActiveIncomingCallReq{UserID: "bob"})
		if err != nil || active.Session == nil || active.Session.CallID != id {
			t.Fatalf("unable to resolve incoming invitation: %v", err)
		}
		if resp, err := s.AcceptCall(callee, accept); !servererrs.ErrCallPermissionDenied.Is(err) || resp != nil {
			t.Fatalf("ticket issued before proof: %v", err)
		}
		advance := func(c context.Context, actor, step string) {
			t.Helper()
			res, err := s.AcceptCall(c, &callrpc.AcceptCallReq{CallID: id, CalleeUserID: actor, KeyStep: step, KeyMessage: proof, KeyProof: proof})
			if err != nil || res.KeyState == nil || res.LiveKit != nil {
				t.Fatalf("%s must change proof state without issuing ticket: %v", step, err)
			}
		}
		advance(callee, "bob", "prove")
		other := metadata.NewIncomingContext(ctx, metadata.Pairs("cohavora-session-id", "other-bob-session"))
		if res, err := s.RejectCall(other, &callrpc.RejectCallReq{CallID: id, CalleeUserID: "bob"}); !servererrs.ErrCallPermissionDenied.Is(err) || res != nil {
			t.Fatalf("a competing device must not reject the claimed invitation: %v", err)
		}
		advance(caller, "alice", "confirm")
		advance(callee, "bob", "status")
		if res, err := s.AcceptCall(other, accept); !servererrs.ErrCallPermissionDenied.Is(err) || res != nil {
			t.Fatalf("different login must be rejected: %v", err)
		}
		res, err := s.AcceptCall(callee, accept)
		if err != nil || res.LiveKit == nil || res.LiveKit.Token == "" {
			t.Fatalf("confirmed session must receive a ticket: %v", err)
		}
		if present, err := rdb.Exists(ctx, s.callRedisKey("key_confirmation", id)).Result(); present != 0 || err != nil {
			t.Fatalf("confirmation must be consumed: %v", err)
		}
		for _, retry := range []struct {
			ctx context.Context
			req *callrpc.AcceptCallReq
		}{
			{callee, accept},
			{other, accept},
			{caller, &callrpc.AcceptCallReq{CallID: id, CalleeUserID: "alice", KeyStep: "confirm", KeyProof: proof}},
		} {
			if res, err := s.AcceptCall(retry.ctx, retry.req); !servererrs.ErrCallAlreadyEnded.Is(err) || res != nil {
				t.Fatalf("accepted invitation must deny retries and replay: %v", err)
			}
		}

		id = start(t, req)
		accept.CallID = id
		advance(callee, "bob", "prove")
		advance(caller, "alice", "confirm")
		closedBefore := len(rtcFake.closedRooms)
		rtcFake.joinTokenErr = errors.New("invite token unavailable")
		if res, err := s.AcceptCall(callee, accept); err == nil || res != nil {
			t.Fatalf("confirmed invitation must return the token issuance error: %v", err)
		}
		assertCancelled(t, id)
		if len(rtcFake.closedRooms) != closedBefore || store.meetings["existing"].Status != constant.InProgress {
			t.Fatal("failed encrypted invitation affected the existing meeting")
		}
		if present, err := rdb.Exists(ctx, s.callRedisKey("active", "bob"), s.callRedisKey("key_confirmation", id), s.callRedisKey("caller_session", id)).Result(); present != 0 || err != nil {
			t.Fatalf("failed encrypted invitation left a busy lock or confirmation: %d, %v", present, err)
		}
	})

	t.Run("password_admission_binds_token_to_joining_login", func(t *testing.T) {
		meetingID := "password-session-" + time.Now().Format("150405.000000000")
		store := &secMeetingStorage{meetings: map[string]*model.MeetingInfo{
			meetingID: {MeetingID: meetingID, CreatorUserID: "host_1", Password: "test-password", Status: constant.InProgress},
		}}
		rtc := &secMeetingRtc{roomExists: true}
		server := newSecServer(store, rtc)
		server.rdb = rdb
		t.Cleanup(func() { _ = server.clearParticipantSession(context.Background(), meetingID, "guest_1") })
		login := func(id string) context.Context {
			return metadata.NewIncomingContext(ctx, metadata.Pairs(sysConstant.OpUserID, "guest_1", "cohavora-session-id", id))
		}
		joined, err := server.JoinMeeting(login("joined-login"), &pbmeeting.JoinMeetingReq{
			MeetingID: meetingID, UserID: "guest_1", Password: "test-password",
		})
		if err != nil || joined.LiveKit == nil || joined.LiveKit.Token == "" {
			t.Fatalf("password join did not issue the initial ticket: %v", err)
		}
		ticket, err := server.GetMeetingToken(login("joined-login"), &pbmeeting.GetMeetingTokenReq{MeetingID: meetingID, UserID: "guest_1"})
		if err != nil || ticket.LiveKit == nil || ticket.LiveKit.Token == "" {
			t.Fatalf("joining login could not get a new ticket: %v", err)
		}
		other, err := server.GetMeetingToken(login("other-login"), &pbmeeting.GetMeetingTokenReq{MeetingID: meetingID, UserID: "guest_1"})
		assertMeetingErrCode(t, err, servererrs.MeetingAuthCheckError)
		if other.LiveKit != nil {
			t.Fatal("another login borrowed the joining login's admission")
		}
	})
}

type clusterCallRtc struct{ fakeCallRtc }

func (*clusterCallRtc) GetRoom(context.Context, string) (*lklivekit.Room, error) {
	return &lklivekit.Room{Sid: "RM_existing"}, nil
}
