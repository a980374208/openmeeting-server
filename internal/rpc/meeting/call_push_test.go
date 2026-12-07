package meeting

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/callrpc"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/push"
	"github.com/openimsdk/openmeeting-server/pkg/rpcclient"
	pbmeeting "github.com/openimsdk/protocol/openmeeting/meeting"
	pbuser "github.com/openimsdk/protocol/openmeeting/user"
)

type recordedPush struct {
	provider string
	userID   string
	deviceID string
	msg      push.WakePayload
}

type capturingPushProvider struct {
	name string
	mu   sync.Mutex
	ch   chan recordedPush
	sent []recordedPush
}

func newCapturingPushProvider(name string) *capturingPushProvider {
	return &capturingPushProvider{
		name: name,
		ch:   make(chan recordedPush, 32),
	}
}

func (p *capturingPushProvider) Name() string { return p.name }
func (p *capturingPushProvider) Send(_ context.Context, target *model.PushDeviceToken, msg push.WakePayload) push.SendResult {
	rec := recordedPush{
		provider: p.name,
		userID:   target.UserID,
		deviceID: target.DeviceID,
		msg:      msg,
	}
	p.mu.Lock()
	p.sent = append(p.sent, rec)
	p.mu.Unlock()
	p.ch <- rec
	return push.SendResult{Delivered: true}
}

func waitPushEvent(t *testing.T, ch <-chan recordedPush, wantType string) recordedPush {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case rec := <-ch:
			if rec.msg.Type == wantType {
				return rec
			}
		case <-deadline:
			t.Fatalf("timed out waiting for push event type=%s", wantType)
			return recordedPush{}
		}
	}
}

func TestPushTokenLifecycle_AccountSwitch_CallHooks_AndLogoutCleanup(t *testing.T) {
	resetMemCalls()
	pushStore := newMemPushTokenStore()
	miFake := newCapturingPushProvider(push.ProviderMiPush)
	dispatcher := push.NewDispatcherWithProviders(pushStore, 2*time.Second, miFake)

	store := &fakeCallMeetingStorage{meetings: make(map[string]*model.MeetingInfo)}
	rtcFake := &fakeCallRtc{}
	userFinder := &fakeCallUserFinder{
		users: map[string]*pbuser.UserInfo{
			"u_alice": {UserID: "u_alice", Nickname: "Alice"},
			"u_bob":   {UserID: "u_bob", Nickname: "Bob"},
		},
	}

	srv := &meetingServer{
		meetingStorageHandler: store,
		meetingRtc:            rtcFake,
		userRpc:               rpcclient.NewUser(userFinder),
		pushTokenStore:        pushStore,
		pushDispatcher:        dispatcher,
	}

	// 1. IDOR guard rejects mismatched userID when authenticated context is present.
	_, err := srv.RegisterPushToken(ctxWithOpUser("u_alice"), &callrpc.RegisterPushTokenReq{
		UserID:   "u_bob",
		DeviceID: "dev_shared",
		Platform: push.PlatformAndroid,
		Provider: push.ProviderMiPush,
		Token:    "tok_shared",
	})
	assertMeetingErrCode(t, err, servererrs.MeetingAuthCheckError)

	// 2. Register on Alice, then switch account on same (provider, token) to Bob -> reassigns ownership.
	if _, err := srv.RegisterPushToken(ctxWithOpUser("u_alice"), &callrpc.RegisterPushTokenReq{
		DeviceID: "dev_shared",
		Platform: push.PlatformAndroid,
		Provider: push.ProviderMiPush,
		Token:    "tok_shared",
		AppID:    "com.cohavora.android",
	}); err != nil {
		t.Fatalf("RegisterPushToken alice: %v", err)
	}
	if _, err := srv.RegisterPushToken(ctxWithOpUser("u_bob"), &callrpc.RegisterPushTokenReq{
		DeviceID: "dev_bob_new",
		Platform: push.PlatformAndroid,
		Provider: push.ProviderMiPush,
		Token:    "tok_shared",
		AppID:    "com.cohavora.android",
	}); err != nil {
		t.Fatalf("RegisterPushToken bob: %v", err)
	}
	aliceTokens, _ := pushStore.FindByUserID(context.Background(), "u_alice")
	bobTokens, _ := pushStore.FindByUserID(context.Background(), "u_bob")
	if len(aliceTokens) != 0 || len(bobTokens) != 1 || bobTokens[0].DeviceID != "dev_bob_new" {
		t.Fatalf("account switch token reassignment failed: alice=%d bob=%+v", len(aliceTokens), bobTokens)
	}

	// 3. StartCall -> call.incoming, CancelCall -> call.cancelled.
	start1, err := srv.StartCall(ctxWithOpUser("u_alice"), &callrpc.StartCallReq{
		CallerUserID: "u_alice",
		CalleeUserID: "u_bob",
		Mode:         callrpc.CallModeDirect,
	})
	if err != nil {
		t.Fatalf("StartCall #1 failed: %v", err)
	}
	pIn := waitPushEvent(t, miFake.ch, push.EventCallIncoming)
	if pIn.userID != "u_bob" || pIn.msg.CallID != start1.Session.CallID {
		t.Fatalf("unexpected incoming push: %+v", pIn)
	}

	if _, err := srv.CancelCall(ctxWithOpUser("u_alice"), &callrpc.CancelCallReq{
		CallID:       start1.Session.CallID,
		CallerUserID: "u_alice",
	}); err != nil {
		t.Fatalf("CancelCall #1 failed: %v", err)
	}
	pCancel := waitPushEvent(t, miFake.ch, push.EventCallCancelled)
	if pCancel.msg.CallID != start1.Session.CallID {
		t.Fatalf("unexpected cancel push: %+v", pCancel)
	}

	// 4. StartCall #2 + AcceptCall -> call.incoming + call.ended.
	start2, err := srv.StartCall(ctxWithOpUser("u_alice"), &callrpc.StartCallReq{
		CallerUserID: "u_alice",
		CalleeUserID: "u_bob",
		Mode:         callrpc.CallModeDirect,
	})
	if err != nil {
		t.Fatalf("StartCall #2 failed: %v", err)
	}
	waitPushEvent(t, miFake.ch, push.EventCallIncoming)
	if _, err := srv.AcceptCall(ctxWithOpUser("u_bob"), &callrpc.AcceptCallReq{
		CallID:       start2.Session.CallID,
		CalleeUserID: "u_bob",
	}); err != nil {
		t.Fatalf("AcceptCall #2 failed: %v", err)
	}
	pEndAccept := waitPushEvent(t, miFake.ch, push.EventCallEnded)
	if pEndAccept.msg.CallID != start2.Session.CallID {
		t.Fatalf("expected call.ended on AcceptCall, got %+v", pEndAccept)
	}

	// 5. StartCall #3 + RejectCall -> call.incoming + call.ended.
	start3, err := srv.StartCall(ctxWithOpUser("u_alice"), &callrpc.StartCallReq{
		CallerUserID: "u_alice",
		CalleeUserID: "u_bob",
		Mode:         callrpc.CallModeDirect,
	})
	if err != nil {
		t.Fatalf("StartCall #3 failed: %v", err)
	}
	waitPushEvent(t, miFake.ch, push.EventCallIncoming)
	if _, err := srv.RejectCall(ctxWithOpUser("u_bob"), &callrpc.RejectCallReq{
		CallID:       start3.Session.CallID,
		CalleeUserID: "u_bob",
		Reason:       "declined",
	}); err != nil {
		t.Fatalf("RejectCall #3 failed: %v", err)
	}
	pEndReject := waitPushEvent(t, miFake.ch, push.EventCallEnded)
	if pEndReject.msg.CallID != start3.Session.CallID {
		t.Fatalf("expected call.ended on RejectCall, got %+v", pEndReject)
	}

	// 6. CleanPreviousMeetings(Logout) deletes user push tokens.
	if _, err := srv.CleanPreviousMeetings(context.Background(), &pbmeeting.CleanPreviousMeetingsReq{
		UserID:     "u_bob",
		ReasonCode: int32(pbmeeting.KickOffReason_Logout),
	}); err != nil {
		t.Fatalf("CleanPreviousMeetings failed: %v", err)
	}
	bobAfterLogout, _ := pushStore.FindByUserID(context.Background(), "u_bob")
	if len(bobAfterLogout) != 0 {
		t.Fatalf("expected bob push tokens cleared on logout, got %+v", bobAfterLogout)
	}
}
