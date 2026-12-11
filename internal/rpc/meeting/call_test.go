package meeting

import (
	"context"
	"errors"
	"testing"
	"time"

	lklivekit "github.com/livekit/protocol/livekit"
	"github.com/openimsdk/openmeeting-server/pkg/callrpc"
	"github.com/openimsdk/openmeeting-server/pkg/common/constant"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/contactrpc"
	"github.com/openimsdk/openmeeting-server/pkg/events"
	"github.com/openimsdk/openmeeting-server/pkg/rpcclient"
	pbmeeting "github.com/openimsdk/protocol/openmeeting/meeting"
	pbuser "github.com/openimsdk/protocol/openmeeting/user"
	"github.com/openimsdk/tools/errs"
	goredis "github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

type fakeCallMeetingStorage struct {
	meetings map[string]*model.MeetingInfo
	seq      int
}

func (f *fakeCallMeetingStorage) TakeWithError(ctx context.Context, meetingID string) (*model.MeetingInfo, error) {
	m, ok := f.meetings[meetingID]
	if !ok {
		return nil, errs.ErrRecordNotFound.WrapMsg("not found")
	}
	return m, nil
}
func (f *fakeCallMeetingStorage) Create(ctx context.Context, meetings []*model.MeetingInfo) error {
	for _, m := range meetings {
		f.meetings[m.MeetingID] = m
	}
	return nil
}
func (f *fakeCallMeetingStorage) Update(ctx context.Context, meetingID string, updateData map[string]any) error {
	m, ok := f.meetings[meetingID]
	if !ok {
		return errs.ErrRecordNotFound.WrapMsg("not found")
	}
	if inv, ok := updateData["invitee_user_ids"].([]string); ok {
		m.InviteeUserIDs = inv
	}
	if st, ok := updateData["status"].(string); ok {
		m.Status = st
	}
	return nil
}
func (f *fakeCallMeetingStorage) Delete(ctx context.Context, meetingID string) error {
	delete(f.meetings, meetingID)
	return nil
}
func (f *fakeCallMeetingStorage) FindByStatus(ctx context.Context, status []string, userID string) ([]*model.MeetingInfo, error) {
	return nil, nil
}
func (f *fakeCallMeetingStorage) FindByMeetingIDs(ctx context.Context, meetingIDs []string) ([]*model.MeetingInfo, error) {
	var out []*model.MeetingInfo
	for _, id := range meetingIDs {
		if m, ok := f.meetings[id]; ok {
			out = append(out, m)
		}
	}
	return out, nil
}
func (f *fakeCallMeetingStorage) TakeCatalog(ctx context.Context, meetingID string) (*model.MeetingInfo, error) {
	return f.TakeWithError(ctx, meetingID)
}
func (f *fakeCallMeetingStorage) GenerateMeetingID(ctx context.Context) (string, error) {
	f.seq++
	return "900000001", nil
}

type fakeCallUserFinder struct {
	users map[string]*pbuser.UserInfo
}

func (f *fakeCallUserFinder) GetUsersInfos(ctx context.Context, userIDs []string) ([]*pbuser.UserInfo, error) {
	var out []*pbuser.UserInfo
	for _, id := range userIDs {
		if u, ok := f.users[id]; ok {
			out = append(out, u)
		}
	}
	return out, nil
}

type fakeContactClient struct {
	contactrpc.ContactDirectoryServiceClient
	blocked map[string]bool // "owner:target"
}

func (f *fakeContactClient) CheckBlocked(ctx context.Context, req *contactrpc.CheckBlockedReq, opts ...grpc.CallOption) (*contactrpc.CheckBlockedResp, error) {
	return &contactrpc.CheckBlockedResp{Blocked: f.blocked[req.OwnerUserID+":"+req.TargetUserID]}, nil
}

type fakeCallRtc struct {
	fakeMeetingRtc
	createRoomCount int
	rooms           []*lklivekit.Room
	closedRooms     []string
	joinTokenErr    error
	creatorTokenErr error
}

func (f *fakeCallRtc) GetAllRooms(ctx context.Context) ([]*lklivekit.Room, error) {
	return f.rooms, nil
}
func (f *fakeCallRtc) GetParticipantUserIDs(ctx context.Context, roomID string) ([]string, error) {
	var out []string
	for _, p := range f.participants {
		out = append(out, p.Identity)
	}
	return out, nil
}
func (f *fakeCallRtc) CreateRoom(ctx context.Context, roomID, identify string, roomMetaData *pbmeeting.MeetingMetadata, participantMetaData *pbmeeting.ParticipantMetaData) (string, string, string, error) {
	f.createRoomCount++
	if f.creatorTokenErr != nil {
		return "RM_" + roomID, "", "", f.creatorTokenErr
	}
	return "RM_" + roomID, "tok_caller_" + identify, "wss://lk.test", nil
}
func (f *fakeCallRtc) GetJoinToken(ctx context.Context, roomID, identity string, metadata *pbmeeting.ParticipantMetaData, isListener bool) (string, string, error) {
	if f.joinTokenErr != nil {
		return "", "", f.joinTokenErr
	}
	return "tok_" + identity, "wss://lk.test", nil
}
func (f *fakeCallRtc) CloseRoom(ctx context.Context, roomID string) error {
	f.closedRooms = append(f.closedRooms, roomID)
	return nil
}
func (f *fakeCallRtc) UpdateMetaData(ctx context.Context, updateData *pbmeeting.MeetingMetadata) error {
	return nil
}

func resetMemCalls() {
	testMemCalls.mu.Lock()
	testMemCalls.sessions = make(map[string]callrpc.CallSessionDTO)
	testMemCalls.active = make(map[string]string)
	testMemCalls.mu.Unlock()
}

func TestDirectCallLazyRoomCreationAndGlare(t *testing.T) {
	resetMemCalls()
	ctx := context.Background()
	store := &fakeCallMeetingStorage{meetings: make(map[string]*model.MeetingInfo)}
	rtcFake := &fakeCallRtc{}
	contactFake := &fakeContactClient{blocked: map[string]bool{"u_blocked:u_alice": true}}
	userFinder := &fakeCallUserFinder{
		users: map[string]*pbuser.UserInfo{
			"u_alice":   {UserID: "u_alice", Nickname: "Alice"},
			"u_bob":     {UserID: "u_bob", Nickname: "Bob"},
			"u_blocked": {UserID: "u_blocked", Nickname: "Blocked"},
		},
	}

	srv := &meetingServer{
		meetingStorageHandler: store,
		meetingRtc:            rtcFake,
		userRpc:               rpcclient.NewUser(userFinder),
		contactRpc:            contactFake,
	}

	// 1. Blocked target rejects immediately without creating a room.
	if _, err := srv.StartCall(ctx, &callrpc.StartCallReq{
		CallerUserID: "u_alice",
		CalleeUserID: "u_blocked",
		Mode:         callrpc.CallModeDirect,
	}); err == nil {
		t.Fatalf("expected blocked error")
	}

	// 2. Start direct call: must NOT allocate a LiveKit room yet (Lazy Room Creation).
	startResp, err := srv.StartCall(ctx, &callrpc.StartCallReq{
		CallerUserID: "u_alice",
		CalleeUserID: "u_bob",
		Mode:         callrpc.CallModeDirect,
		MediaType:    callrpc.CallMediaAudio,
	})
	if err != nil {
		t.Fatalf("StartCall failed: %v", err)
	}
	if rtcFake.createRoomCount != 0 || len(store.meetings) != 0 {
		t.Fatalf("expected 0 rooms before accept, got rooms=%d meetings=%d", rtcFake.createRoomCount, len(store.meetings))
	}

	// 3. Glare: Bob simultaneously calling Alice must return ErrCallBusy.
	if _, err := srv.StartCall(ctx, &callrpc.StartCallReq{
		CallerUserID: "u_bob",
		CalleeUserID: "u_alice",
		Mode:         callrpc.CallModeDirect,
	}); err == nil {
		t.Fatalf("expected busy error on concurrent glare call")
	} else if codeErr, ok := errs.Unwrap(err).(errs.CodeError); !ok || codeErr.Code() != servererrs.CallBusyError {
		t.Fatalf("expected CallBusyError, got %v", err)
	}

	// 4. Reconnect lookup returns active ringing call for Bob.
	activeResp, err := srv.GetActiveIncomingCall(ctx, &callrpc.GetActiveIncomingCallReq{UserID: "u_bob"})
	if err != nil || activeResp.Session == nil || activeResp.Session.CallID != startResp.Session.CallID {
		t.Fatalf("expected active incoming call %s, got %+v", startResp.Session.CallID, activeResp)
	}

	// 5. Bob accepts -> lazily creates room once and returns callee credentials.
	accResp, err := srv.AcceptCall(ctx, &callrpc.AcceptCallReq{
		CallID:       startResp.Session.CallID,
		CalleeUserID: "u_bob",
	})
	if err != nil {
		t.Fatalf("AcceptCall failed: %v", err)
	}
	if rtcFake.createRoomCount != 1 {
		t.Fatalf("expected 1 lazily created room, got %d", rtcFake.createRoomCount)
	}
	if accResp.LiveKit.MeetingID == "" || accResp.LiveKit.Token == "" {
		t.Fatalf("expected livekit credentials on accept, got %+v", accResp.LiveKit)
	}

	// 6. Second accept/cancel after acceptance must fail with CallAlreadyEnded.
	if _, err := srv.CancelCall(ctx, &callrpc.CancelCallReq{
		CallID:       startResp.Session.CallID,
		CallerUserID: "u_alice",
	}); err == nil {
		t.Fatalf("expected error canceling already accepted call")
	}
}

func TestAcceptCallCompensation_DirectClosesRoomAndInvitePreservesExistingRoom(t *testing.T) {
	resetMemCalls()
	ctx := context.Background()
	store := &fakeCallMeetingStorage{meetings: make(map[string]*model.MeetingInfo)}
	rtcFake := &fakeCallRtc{joinTokenErr: errors.New("livekit sign error")}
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
	}
	t.Run("creator ticket fails after LiveKit creates the room", func(t *testing.T) {
		rtcFake.creatorTokenErr = errors.New("creator token failed")
		start, err := srv.StartCall(ctx, &callrpc.StartCallReq{CallerUserID: "u_alice", CalleeUserID: "u_bob"})
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := srv.AcceptCall(ctx, &callrpc.AcceptCallReq{CallID: start.Session.CallID, CalleeUserID: "u_bob"}); !errors.Is(err, rtcFake.creatorTokenErr) || resp != nil {
			t.Fatalf("partial creation must return the original error without credentials: %v", err)
		}
		if len(rtcFake.closedRooms) != 1 || rtcFake.closedRooms[0] != "900000001" || len(store.meetings) != 0 {
			t.Fatalf("partially created room must be closed before any meeting is saved, closed=%v", rtcFake.closedRooms)
		}
		failed, err := srv.getCallSession(ctx, start.Session.CallID)
		if err != nil || failed.State != callrpc.CallStateCancelled {
			t.Fatalf("partial creation must persist cancelled: %+v, %v", failed, err)
		}
		rtcFake.creatorTokenErr = nil
		rtcFake.closedRooms = nil
	})

	// 1. Direct call: CreateRoom succeeds, GetJoinToken fails -> closes new direct room & marks Completed.
	startDirect, err := srv.StartCall(ctx, &callrpc.StartCallReq{
		CallerUserID: "u_alice",
		CalleeUserID: "u_bob",
		Mode:         callrpc.CallModeDirect,
	})
	if err != nil {
		t.Fatalf("StartCall direct failed: %v", err)
	}
	if _, err := srv.AcceptCall(ctx, &callrpc.AcceptCallReq{
		CallID:       startDirect.Session.CallID,
		CalleeUserID: "u_bob",
	}); err == nil {
		t.Fatalf("expected AcceptCall failure when GetJoinToken errors")
	}
	if len(rtcFake.closedRooms) != 1 || rtcFake.closedRooms[0] != "900000001" {
		t.Fatalf("expected newly created direct room closed on failure, got %v", rtcFake.closedRooms)
	}
	if store.meetings["900000001"] == nil || store.meetings["900000001"].Status != constant.Completed {
		t.Fatalf("expected newly created direct meeting marked Completed, got %+v", store.meetings["900000001"])
	}
	failed, err := srv.getCallSession(ctx, startDirect.Session.CallID)
	if err != nil || failed.State != callrpc.CallStateCancelled {
		t.Fatalf("direct acceptance failure must persist cancelled, got %+v: %v", failed, err)
	}

	// 2. Meeting invite: GetJoinToken fails -> MUST NOT close the existing meeting room!
	rtcFake.closedRooms = nil
	e2eeOff := false
	store.meetings["existing_room_1"] = &model.MeetingInfo{
		MeetingID:    "existing_room_1",
		Status:       constant.InProgress,
		E2EERequired: &e2eeOff,
	}
	rtcFake.participants = []*lklivekit.ParticipantInfo{{Identity: "u_alice"}}
	startInvite, err := srv.StartCall(ctx, &callrpc.StartCallReq{
		CallerUserID: "u_alice",
		CalleeUserID: "u_bob",
		Mode:         callrpc.CallModeMeetingInvite,
		MeetingID:    "existing_room_1",
	})
	if err != nil {
		t.Fatalf("StartCall invite failed: %v", err)
	}
	if _, err := srv.AcceptCall(ctx, &callrpc.AcceptCallReq{
		CallID:       startInvite.Session.CallID,
		CalleeUserID: "u_bob",
	}); err == nil {
		t.Fatalf("expected AcceptCall invite failure when GetJoinToken errors")
	}
	if len(rtcFake.closedRooms) != 0 {
		t.Fatalf("meeting_invite failure must NEVER close existing room, closed=%v", rtcFake.closedRooms)
	}
	if store.meetings["existing_room_1"].Status != constant.InProgress {
		t.Fatalf("existing room status altered unexpectedly: %s", store.meetings["existing_room_1"].Status)
	}
	failed, err = srv.getCallSession(ctx, startInvite.Session.CallID)
	if err != nil || failed.State != callrpc.CallStateCancelled {
		t.Fatalf("invite acceptance failure must persist cancelled, got %+v: %v", failed, err)
	}
	rtcFake.joinTokenErr = nil
	retry, err := srv.StartCall(ctx, &callrpc.StartCallReq{
		CallerUserID: "u_alice", CalleeUserID: "u_bob", Mode: callrpc.CallModeMeetingInvite, MeetingID: "existing_room_1",
	})
	if err != nil || retry.Session.CallID == startInvite.Session.CallID {
		t.Fatalf("new invitation must remain possible after failure, got %+v: %v", retry, err)
	}
	if resp, err := srv.AcceptCall(ctx, &callrpc.AcceptCallReq{CallID: retry.Session.CallID, CalleeUserID: "u_bob"}); err != nil || resp.LiveKit == nil || resp.LiveKit.Token == "" {
		t.Fatalf("new invitation must issue a ticket: %v", err)
	}
}

type webhookStubRedis struct {
	goredis.UniversalClient
	kv map[string]string
}

func (w *webhookStubRedis) Set(_ context.Context, key string, val interface{}, _ time.Duration) *goredis.StatusCmd {
	return goredis.NewStatusResult("OK", nil)
}

func TestHandleLiveKitWebhookEvent_AgentFilterDedupAndOrdering(t *testing.T) {
	ctx := context.Background()
	srv := &meetingServer{
		eventHub: events.NewHub(&webhookStubRedis{kv: map[string]string{}}),
	}

	// 1. Agent identities (lk-agent-, agent-, agent_, bot_, ParticipantInfo_AGENT) are skipped safely.
	for _, tc := range []callrpc.LiveKitWebhookEventReq{
		{Event: "participant_joined", RoomName: "r1", ParticipantIdentity: "lk-agent-transcriber"},
		{Event: "participant_joined", RoomName: "r1", ParticipantIdentity: "agent-123"},
		{Event: "participant_joined", RoomName: "r1", ParticipantIdentity: "u_custom", ParticipantKind: "AGENT"},
	} {
		resp, err := srv.HandleLiveKitWebhookEvent(ctx, &tc)
		if err != nil || !resp.Handled {
			t.Fatalf("expected agent webhook ignored cleanly: tc=%+v resp=%+v err=%v", tc, resp, err)
		}
	}

	// 2. EventID deduplication & monotonic CreatedAt ordering.
	if !srv.allowWebhookEvent(ctx, "evt_1", "participant_joined", "r1", "u_1", 100) {
		t.Fatalf("first event should be allowed")
	}
	if srv.allowWebhookEvent(ctx, "evt_1", "participant_joined", "r1", "u_1", 100) {
		t.Fatalf("duplicate eventID evt_1 must be rejected")
	}
	// Same-second join -> left transition is valid.
	if !srv.allowWebhookEvent(ctx, "evt_2", "participant_left", "r1", "u_1", 100) {
		t.Fatalf("same-second leave after join should be allowed")
	}
	// Stale join arriving after leave at same or older timestamp must be rejected.
	if srv.allowWebhookEvent(ctx, "evt_3", "participant_joined", "r1", "u_1", 100) {
		t.Fatalf("stale join in same second after leave must be rejected")
	}
	if srv.allowWebhookEvent(ctx, "evt_4", "participant_joined", "r1", "u_1", 99) {
		t.Fatalf("older timestamp event must be rejected")
	}
}
