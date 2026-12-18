package meeting

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	lklivekit "github.com/livekit/protocol/livekit"
	"github.com/openimsdk/openmeeting-server/pkg/callrpc"
	"github.com/openimsdk/openmeeting-server/pkg/common/constant"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/rpcclient"
	"github.com/openimsdk/openmeeting-server/pkg/rtc"
	sysConstant "github.com/openimsdk/protocol/constant"
	pbmeeting "github.com/openimsdk/protocol/openmeeting/meeting"
	pbuser "github.com/openimsdk/protocol/openmeeting/user"
	"github.com/openimsdk/protocol/wrapperspb"
	"github.com/openimsdk/tools/errs"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

type secMeetingStorage struct {
	meetings map[string]*model.MeetingInfo
}

func (s *secMeetingStorage) TakeWithError(_ context.Context, meetingID string) (*model.MeetingInfo, error) {
	m, ok := s.meetings[meetingID]
	if !ok {
		return nil, errs.ErrRecordNotFound.WrapMsg("meeting not found")
	}
	return m, nil
}
func (s *secMeetingStorage) Create(_ context.Context, meetings []*model.MeetingInfo) error {
	for _, m := range meetings {
		s.meetings[m.MeetingID] = m
	}
	return nil
}
func (s *secMeetingStorage) Update(_ context.Context, meetingID string, updateData map[string]any) error {
	m, ok := s.meetings[meetingID]
	if !ok {
		return errs.ErrRecordNotFound.WrapMsg("meeting not found")
	}
	if v, ok := updateData["title"].(string); ok {
		m.Title = v
	}
	if v, ok := updateData["password"].(string); ok {
		m.Password = v
	}
	if v, ok := updateData["setting"].(string); ok {
		m.Setting = v
	}
	if v, ok := updateData["status"].(string); ok {
		m.Status = v
	}
	return nil
}
func (s *secMeetingStorage) Delete(_ context.Context, meetingID string) error {
	delete(s.meetings, meetingID)
	return nil
}
func (s *secMeetingStorage) FindByStatus(_ context.Context, status []string, userID string) ([]*model.MeetingInfo, error) {
	var out []*model.MeetingInfo
	statusSet := make(map[string]bool, len(status))
	for _, st := range status {
		statusSet[st] = true
	}
	for _, m := range s.meetings {
		if len(statusSet) > 0 && !statusSet[m.Status] {
			continue
		}
		if userID == "" || m.CreatorUserID == userID {
			out = append(out, m)
			continue
		}
		for _, inv := range m.InviteeUserIDs {
			if inv == userID {
				out = append(out, m)
				break
			}
		}
	}
	return out, nil
}
func (s *secMeetingStorage) FindByMeetingIDs(_ context.Context, meetingIDs []string) ([]*model.MeetingInfo, error) {
	var out []*model.MeetingInfo
	for _, id := range meetingIDs {
		if m, ok := s.meetings[id]; ok {
			out = append(out, m)
		}
	}
	return out, nil
}
func (s *secMeetingStorage) TakeCatalog(ctx context.Context, meetingID string) (*model.MeetingInfo, error) {
	return s.TakeWithError(ctx, meetingID)
}
func (s *secMeetingStorage) GenerateMeetingID(_ context.Context) (string, error) {
	return "800000001", nil
}

type secMeetingRtc struct {
	rtc.MeetingRtc
	roomExists     bool
	roomMeta       *pbmeeting.MeetingMetadata
	createdMeta    *pbmeeting.MeetingMetadata
	updatedMetas   []*pbmeeting.MeetingMetadata
	participants   []*lklivekit.ParticipantInfo
	muteErrByKey   map[string]error // "<userID>:<mimeType>" -> err
	toggleCalls    []string         // "<userID>:<mimeType>:<mute>"
	sentSystemMsgs []*pbmeeting.NotifyMeetingData
}

func (r *secMeetingRtc) GetAllRooms(_ context.Context) ([]*lklivekit.Room, error) {
	if !r.roomExists {
		return nil, nil
	}
	return []*lklivekit.Room{{Name: "800000001"}}, nil
}
func (r *secMeetingRtc) GetRoom(_ context.Context, _ string) (*lklivekit.Room, error) {
	if !r.roomExists {
		return nil, errs.ErrRecordNotFound.WrapMsg("not found")
	}
	return &lklivekit.Room{Name: "800000001"}, nil
}
func (r *secMeetingRtc) GetRoomData(_ context.Context, _ string) (*pbmeeting.MeetingMetadata, error) {
	if r.roomMeta == nil {
		return nil, errs.ErrRecordNotFound.WrapMsg("not found")
	}
	return r.roomMeta, nil
}
func (r *secMeetingRtc) CreateRoom(_ context.Context, roomID, identify string, roomMetaData *pbmeeting.MeetingMetadata, _ *pbmeeting.ParticipantMetaData) (string, string, string, error) {
	r.roomExists = true
	r.createdMeta = roomMetaData
	r.roomMeta = roomMetaData
	return "RM_" + roomID, "tok_" + identify, "wss://lk.test", nil
}
func (r *secMeetingRtc) RemoveParticipant(_ context.Context, _, userID string) error {
	r.participants = slices.DeleteFunc(r.participants, func(p *lklivekit.ParticipantInfo) bool { return p.Identity == userID })
	return nil
}
func (r *secMeetingRtc) UpdateMetaData(_ context.Context, info *pbmeeting.MeetingMetadata) error {
	r.updatedMetas = append(r.updatedMetas, info)
	r.roomMeta = info
	return nil
}
func (r *secMeetingRtc) GetJoinToken(_ context.Context, _ string, identity string, _ *pbmeeting.ParticipantMetaData, _ bool) (string, string, error) {
	return "tok_" + identity, "wss://lk.test", nil
}
func (r *secMeetingRtc) ListParticipants(_ context.Context, _ string) ([]*lklivekit.ParticipantInfo, error) {
	return r.participants, nil
}
func (r *secMeetingRtc) GetParticipantUserIDs(_ context.Context, _ string) ([]string, error) {
	out := make([]string, 0, len(r.participants))
	for _, p := range r.participants {
		out = append(out, p.Identity)
	}
	return out, nil
}
func (r *secMeetingRtc) ToggleMimeStream(_ context.Context, _, userID, mimeType string, mute bool) error {
	r.toggleCalls = append(r.toggleCalls, fmt.Sprintf("%s:%s:%t", userID, mimeType, mute))
	if r.muteErrByKey != nil {
		if err, ok := r.muteErrByKey[userID+":"+mimeType]; ok {
			return err
		}
	}
	return nil
}
func (r *secMeetingRtc) SendRoomData(_ context.Context, _ string, _ *[]string, sendData *pbmeeting.NotifyMeetingData) error {
	r.sentSystemMsgs = append(r.sentSystemMsgs, sendData)
	return nil
}

func ctxWithOpUser(userID string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs(sysConstant.OpUserID, userID))
}

func newSecServer(store *secMeetingStorage, rtcFake *secMeetingRtc) *meetingServer {
	users := &fakeCallUserFinder{
		users: map[string]*pbuser.UserInfo{
			"host_1":  {UserID: "host_1", Nickname: "Host"},
			"co_1":    {UserID: "co_1", Nickname: "CoHost"},
			"guest_1": {UserID: "guest_1", Nickname: "Guest"},
			"inv_1":   {UserID: "inv_1", Nickname: "Invitee"},
		},
	}
	return &meetingServer{
		meetingStorageHandler: store,
		meetingRtc:            rtcFake,
		userRpc:               rpcclient.NewUser(users),
	}
}

func assertMeetingErrCode(t *testing.T, err error, want int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error code %d, got nil", want)
	}
	ce, ok := errs.Unwrap(err).(errs.CodeError)
	if !ok || ce.Code() != want {
		t.Fatalf("got err=%v (code=%v), want code %d", err, ce, want)
	}
}

func TestDuplicateLoginNotificationCarriesExplicitZero(t *testing.T) {
	rtc := &secMeetingRtc{}
	srv := newSecServer(&secMeetingStorage{}, rtc)
	if err := srv.notifyKickOffMeetingInfo2Client(ctxWithOpUser("host_1"), "room", "guest_1", "test", pbmeeting.KickOffReason_DuplicatedLogin); err != nil {
		t.Fatal(err)
	}
	if len(rtc.sentSystemMsgs) != 1 {
		t.Fatalf("expected one notification, got %d", len(rtc.sentSystemMsgs))
	}
	wire, err := proto.Marshal(rtc.sentSystemMsgs[0])
	if err != nil {
		t.Fatal(err)
	}
	var decoded pbmeeting.NotifyMeetingData
	if err := proto.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	kick := decoded.GetKickOffMeetingData()
	if kick == nil || kick.ReasonCode == nil || *kick.ReasonCode != pbmeeting.KickOffReason_DuplicatedLogin {
		t.Fatal("duplicate login omitted its explicit reason")
	}
}

func TestEndMeetingRequiresExplicitKnownAction(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		action                *pbmeeting.MeetingEndType
		wantClose, wantDelete bool
	}{
		{"missing", nil, false, false},
		{"future", pbmeeting.MeetingEndType(99).Enum(), false, false},
		{"cancel", pbmeeting.MeetingEndType_CancelType.Enum(), true, true},
		{"end", pbmeeting.MeetingEndType_EndType.Enum(), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &secMeetingStorage{meetings: map[string]*model.MeetingInfo{
				"room": {MeetingID: "room", CreatorUserID: "host_1", Status: constant.Scheduled},
			}}
			rtc := &keepaliveFakeRtc{}
			srv := newSecServer(store, &rtc.secMeetingRtc)
			srv.meetingRtc = rtc
			_, err := srv.EndMeeting(ctxWithOpUser("host_1"), &pbmeeting.EndMeetingReq{
				MeetingID: "room", UserID: "host_1", EndType: tc.action,
			})
			if (err == nil) != tc.wantClose || (len(rtc.closedRooms) == 1) != tc.wantClose ||
				(store.meetings["room"] == nil) != tc.wantDelete {
				t.Fatalf("unexpected effect: err=%v, closes=%d, deleted=%v", err, len(rtc.closedRooms), store.meetings["room"] == nil)
			}
			if !tc.wantClose && (len(rtc.closedRooms) != 0 || store.meetings["room"].Status != constant.Scheduled) {
				t.Fatal("unsupported action changed meeting")
			}
			if tc.name == "end" && store.meetings["room"].Status != constant.Completed {
				t.Fatal("explicit end did not complete meeting")
			}
		})
	}
}

func TestSecurity_JoinMeeting_PasswordLockInviteAndFirstCreatorBranch(t *testing.T) {
	resetMemCalls()
	now := time.Now().Unix()
	store := &secMeetingStorage{
		meetings: map[string]*model.MeetingInfo{
			"m_pass": {
				MeetingID:       "m_pass",
				Title:           "Pass Room",
				CreatorUserID:   "host_1",
				Password:        "secret99",
				Status:          constant.Scheduled,
				ScheduledTime:   now,
				MeetingDuration: 3600,
				InviteeUserIDs:  []string{"inv_1"},
			},
			"m_locked": {
				MeetingID:       "m_locked",
				Title:           "Locked Room",
				CreatorUserID:   "host_1",
				Password:        "",
				Status:          constant.Scheduled,
				ScheduledTime:   now,
				MeetingDuration: 3600,
				Setting:         `{"lockMeeting":true}`,
				InviteeUserIDs:  []string{"inv_1"},
			},
		},
	}
	rtcFake := &secMeetingRtc{}
	srv := newSecServer(store, rtcFake)

	// 1. First joiner when LiveKit room does not exist yet: wrong password must be rejected.
	_, err := srv.JoinMeeting(ctxWithOpUser("guest_1"), &pbmeeting.JoinMeetingReq{
		MeetingID: "m_pass",
		UserID:    "guest_1",
		Password:  "wrong",
	})
	assertMeetingErrCode(t, err, servererrs.MeetingPasswordError)

	// 2. First joiner with invitee bypasses password when not locked and creates room WITHOUT password in room.Metadata.
	resp, err := srv.JoinMeeting(ctxWithOpUser("inv_1"), &pbmeeting.JoinMeetingReq{
		MeetingID: "m_pass",
		UserID:    "inv_1",
		Password:  "",
	})
	if err != nil || resp.LiveKit == nil || resp.LiveKit.Token == "" {
		t.Fatalf("invited user first-join failed: resp=%+v err=%v", resp, err)
	}
	if rtcFake.createdMeta != nil && rtcFake.createdMeta.Detail != nil &&
		rtcFake.createdMeta.Detail.Info != nil && rtcFake.createdMeta.Detail.Info.CreatorDefinedMeeting != nil &&
		rtcFake.createdMeta.Detail.Info.CreatorDefinedMeeting.Password != "" {
		t.Fatalf("room metadata leaked plaintext password: %q", rtcFake.createdMeta.Detail.Info.CreatorDefinedMeeting.Password)
	}

	// 3. Existing room: wrong password must still be rejected even though room.Metadata password is blank.
	_, err = srv.JoinMeeting(ctxWithOpUser("guest_1"), &pbmeeting.JoinMeetingReq{
		MeetingID: "m_pass",
		UserID:    "guest_1",
		Password:  "",
	})
	assertMeetingErrCode(t, err, servererrs.MeetingPasswordError)

	// 4. Existing room: correct password succeeds.
	respOk, err := srv.JoinMeeting(ctxWithOpUser("guest_1"), &pbmeeting.JoinMeetingReq{
		MeetingID: "m_pass",
		UserID:    "guest_1",
		Password:  "secret99",
	})
	if err != nil || respOk.LiveKit == nil || respOk.LiveKit.Token != "tok_guest_1" {
		t.Fatalf("correct password join failed: resp=%+v err=%v", respOk, err)
	}

	// 5. A locked room rejects ordinary guests and booking invitees without a current invitation.
	rtcFake.roomExists = false
	rtcFake.roomMeta = nil
	_, err = srv.JoinMeeting(ctxWithOpUser("guest_1"), &pbmeeting.JoinMeetingReq{
		MeetingID: "m_locked",
		UserID:    "guest_1",
	})
	assertMeetingErrCode(t, err, servererrs.MeetingAuthCheckError)

	_, err = srv.JoinMeeting(ctxWithOpUser("inv_1"), &pbmeeting.JoinMeetingReq{
		MeetingID: "m_locked",
		UserID:    "inv_1",
	})
	assertMeetingErrCode(t, err, servererrs.MeetingAuthCheckError)

	// A current invitation to this non-E2EE room permits entry until it is cancelled.
	invite := callrpc.CallSessionDTO{
		CallID: "invite1", MeetingID: "m_locked", CallerUserID: "host_1", CalleeUserID: "inv_1",
		Mode: callrpc.CallModeMeetingInvite, State: callrpc.CallStateRinging,
		ExpiresAtMs: time.Now().Add(time.Minute).UnixMilli(),
	}
	if err := srv.saveNewCallSession(context.Background(), invite); err != nil {
		t.Fatal(err)
	}
	respTicket, err := srv.JoinMeeting(ctxWithOpUser("inv_1"), &pbmeeting.JoinMeetingReq{
		MeetingID: "m_locked",
		UserID:    "inv_1",
	})
	if err != nil || respTicket.LiveKit == nil || respTicket.LiveKit.Token == "" {
		t.Fatalf("current invitation did not admit its recipient: %v", err)
	}
	if _, _, err := srv.transitionCallState(context.Background(), invite.CallID, callrpc.CallStateCancelled); err != nil {
		t.Fatal(err)
	}
	denied, err := srv.JoinMeeting(ctxWithOpUser("inv_1"), &pbmeeting.JoinMeetingReq{
		MeetingID: "m_locked", UserID: "inv_1",
	})
	assertMeetingErrCode(t, err, servererrs.MeetingAuthCheckError)
	if denied.LiveKit != nil {
		t.Fatal("cancelled invitation still issued a ticket")
	}
}

func TestSecurity_GetMeetingToken_RequiresAdmissionAndRejectsIDOR(t *testing.T) {
	resetMemCalls()
	store := &secMeetingStorage{
		meetings: map[string]*model.MeetingInfo{
			"m_1": {
				MeetingID:     "m_1",
				Title:         "Secure Room",
				CreatorUserID: "host_1",
				Password:      "p123456",
				Status:        constant.InProgress,
			},
		},
	}
	rtcFake := &secMeetingRtc{
		roomExists: true,
		roomMeta: &pbmeeting.MeetingMetadata{
			Detail: &pbmeeting.MeetingInfoSetting{
				Info: &pbmeeting.MeetingInfo{
					SystemGenerated:       &pbmeeting.SystemGeneratedMeetingInfo{MeetingID: "m_1", CreatorUserID: "host_1"},
					CreatorDefinedMeeting: &pbmeeting.CreatorDefinedMeetingInfo{HostUserID: "host_1"},
				},
			},
		},
	}
	srv := newSecServer(store, rtcFake)

	// 1. Unadmitted user cannot mint a token directly via GetMeetingToken.
	_, err := srv.GetMeetingToken(ctxWithOpUser("guest_1"), &pbmeeting.GetMeetingTokenReq{
		MeetingID: "m_1",
		UserID:    "guest_1",
	})
	assertMeetingErrCode(t, err, servererrs.MeetingAuthCheckError)

	// 2. IDOR spoofing OpUserID != req.UserID must be rejected.
	_, err = srv.GetMeetingToken(ctxWithOpUser("guest_1"), &pbmeeting.GetMeetingTokenReq{
		MeetingID: "m_1",
		UserID:    "host_1",
	})
	assertMeetingErrCode(t, err, servererrs.MeetingAuthCheckError)

	// 3. Host is admitted.
	tokHost, err := srv.GetMeetingToken(ctxWithOpUser("host_1"), &pbmeeting.GetMeetingTokenReq{
		MeetingID: "m_1",
		UserID:    "host_1",
	})
	if err != nil || tokHost.LiveKit == nil || tokHost.LiveKit.Token != "tok_host_1" {
		t.Fatalf("host GetMeetingToken failed: %+v, err=%v", tokHost, err)
	}

	joined, err := srv.JoinMeeting(ctxWithOpUser("guest_1"), &pbmeeting.JoinMeetingReq{
		MeetingID: "m_1",
		UserID:    "guest_1",
		Password:  "p123456",
	})
	if err != nil || joined.LiveKit == nil || joined.LiveKit.Token != "tok_guest_1" {
		t.Fatalf("password admission did not issue the initial ticket: %v", err)
	}
	if !slices.ContainsFunc(rtcFake.roomMeta.PersonalData, func(p *pbmeeting.PersonalData) bool {
		return p.GetUserID() == "guest_1"
	}) {
		t.Fatal("fixture did not retain the guest's room settings")
	}
	// Without a bound login or live membership, stored room settings cannot authorize another ticket.
	withoutSession, err := srv.GetMeetingToken(ctxWithOpUser("guest_1"), &pbmeeting.GetMeetingTokenReq{
		MeetingID: "m_1", UserID: "guest_1",
	})
	assertMeetingErrCode(t, err, servererrs.MeetingAuthCheckError)
	if withoutSession.LiveKit != nil {
		t.Fatal("stored room settings authorized a ticket")
	}
	rtcFake.participants = []*lklivekit.ParticipantInfo{{Identity: "guest_1"}}
	tokGuest, err := srv.GetMeetingToken(ctxWithOpUser("guest_1"), &pbmeeting.GetMeetingTokenReq{
		MeetingID: "m_1",
		UserID:    "guest_1",
	})
	if err != nil || tokGuest.LiveKit == nil || tokGuest.LiveKit.Token != "tok_guest_1" {
		t.Fatalf("admitted guest GetMeetingToken failed: %+v, err=%v", tokGuest, err)
	}
	kicked, err := srv.RemoveParticipants(ctxWithOpUser("host_1"), &pbmeeting.RemoveMeetingParticipantsReq{MeetingID: "m_1", UserID: "host_1", ParticipantUserIDs: []string{"guest_1"}})
	if err != nil || len(kicked.SuccessUserIDList) != 1 {
		t.Fatal("kick failed", err)
	}
	for _, p := range rtcFake.roomMeta.PersonalData {
		if p.GetUserID() == "guest_1" {
			t.Fatal("personal data survived kick")
		}
	}
	_, err = srv.GetMeetingToken(ctxWithOpUser("guest_1"), &pbmeeting.GetMeetingTokenReq{MeetingID: "m_1", UserID: "guest_1"})
	assertMeetingErrCode(t, err, servererrs.MeetingAuthCheckError)

	store.meetings["m_1"].InviteKeyConfirmationRequired = true
	rtcFake.roomMeta.Detail.Info.CreatorDefinedMeeting.CoHostUSerID = []string{"guest_1"}
	_, err = srv.GetMeetingToken(ctxWithOpUser("guest_1"), &pbmeeting.GetMeetingTokenReq{MeetingID: "m_1", UserID: "guest_1"})
	assertMeetingErrCode(t, err, servererrs.MeetingAuthCheckError)
}

func TestSecurity_GetMeetingRedactsPasswordAndUpdateRequiresHost(t *testing.T) {
	store := &secMeetingStorage{
		meetings: map[string]*model.MeetingInfo{
			"m_2": {
				MeetingID:     "m_2",
				Title:         "Board Sync",
				CreatorUserID: "host_1",
				Password:      "top-secret",
				Status:        constant.Scheduled,
			},
		},
	}
	rtcFake := &secMeetingRtc{
		roomExists: true,
		roomMeta: &pbmeeting.MeetingMetadata{
			Detail: &pbmeeting.MeetingInfoSetting{
				Info: &pbmeeting.MeetingInfo{
					SystemGenerated:       &pbmeeting.SystemGeneratedMeetingInfo{MeetingID: "m_2", CreatorUserID: "host_1"},
					CreatorDefinedMeeting: &pbmeeting.CreatorDefinedMeetingInfo{HostUserID: "host_1", CoHostUSerID: []string{"co_1"}},
				},
			},
		},
	}
	srv := newSecServer(store, rtcFake)

	// Guest calling GetMeeting must NOT receive plaintext password.
	_, err := srv.GetMeeting(ctxWithOpUser("guest_1"), &pbmeeting.GetMeetingReq{MeetingID: "m_2", UserID: "guest_1"})
	if !errs.ErrRecordNotFound.Is(err) {
		t.Fatalf("unauthorized meeting should be hidden: %v", err)
	}
	_, missing := srv.GetMeeting(ctxWithOpUser("guest_1"), &pbmeeting.GetMeetingReq{MeetingID: "absent"})
	if missing == nil || missing.Error() != err.Error() {
		t.Fatal("lookup disclosed existence")
	}
	store.meetings["m_2"].InviteeUserIDs = []string{"guest_1"}
	guestResp, err := srv.GetMeeting(ctxWithOpUser("guest_1"), &pbmeeting.GetMeetingReq{
		MeetingID: "m_2",
		UserID:    "guest_1",
	})
	if err != nil {
		t.Fatalf("guest GetMeeting failed: %v", err)
	}
	if got := guestResp.MeetingDetail.Info.CreatorDefinedMeeting.Password; got != "" {
		t.Fatalf("guest GetMeeting leaked password: %q", got)
	}

	listed, err := srv.GetMeetings(ctxWithOpUser("guest_1"), &pbmeeting.GetMeetingsReq{UserID: "guest_1", Status: []string{constant.Scheduled}})
	if err != nil || len(listed.MeetingDetails) != 1 || listed.MeetingDetails[0].Info.CreatorDefinedMeeting.Password != "" {
		t.Fatal("scheduled list failed password redaction", err)
	}
	// Host calling GetMeeting keeps password.
	hostResp, err := srv.GetMeeting(ctxWithOpUser("host_1"), &pbmeeting.GetMeetingReq{
		MeetingID: "m_2",
		UserID:    "host_1",
	})
	if err != nil || hostResp.MeetingDetail.Info.CreatorDefinedMeeting.Password != "top-secret" {
		t.Fatalf("host GetMeeting failed or missing password: %+v err=%v", hostResp, err)
	}

	// Guest cannot UpdateMeeting.
	_, err = srv.UpdateMeeting(ctxWithOpUser("guest_1"), &pbmeeting.UpdateMeetingRequest{
		MeetingID:      "m_2",
		UpdatingUserID: "guest_1",
		Title:          wrapperspb.String("Hacked"),
	})
	assertMeetingErrCode(t, err, servererrs.MeetingAuthCheckError)

	// Co-host can UpdateMeeting, and room metadata update strips password.
	if _, err := srv.UpdateMeeting(ctxWithOpUser("co_1"), &pbmeeting.UpdateMeetingRequest{
		MeetingID:      "m_2",
		UpdatingUserID: "co_1",
		Title:          wrapperspb.String("Updated Board Sync"),
	}); err != nil {
		t.Fatalf("co-host UpdateMeeting failed: %v", err)
	}
	if store.meetings["m_2"].Title != "Updated Board Sync" {
		t.Fatalf("expected title updated, got %q", store.meetings["m_2"].Title)
	}
	if rtcFake.roomMeta.Detail.Info.CreatorDefinedMeeting.Password != "" {
		t.Fatalf("UpdateMeeting leaked password into room metadata: %q", rtcFake.roomMeta.Detail.Info.CreatorDefinedMeeting.Password)
	}
}

func TestSecurity_OperateRoomAllStream_MergesErrorsAndFiltersNotification(t *testing.T) {
	store := &secMeetingStorage{meetings: map[string]*model.MeetingInfo{}}
	rtcFake := &secMeetingRtc{
		roomExists: true,
		roomMeta: &pbmeeting.MeetingMetadata{
			Detail: &pbmeeting.MeetingInfoSetting{
				Info: &pbmeeting.MeetingInfo{
					SystemGenerated:       &pbmeeting.SystemGeneratedMeetingInfo{MeetingID: "m_3", CreatorUserID: "host_1"},
					CreatorDefinedMeeting: &pbmeeting.CreatorDefinedMeetingInfo{HostUserID: "host_1", CoHostUSerID: []string{"co_1"}},
				},
			},
		},
		participants: []*lklivekit.ParticipantInfo{
			{Identity: "host_1"},
			{Identity: "u_no_audio"},
			{Identity: "u_fail_video"},
		},
		muteErrByKey: map[string]error{
			"u_no_audio:audio":   errs.ErrRecordNotFound.WrapMsg("no audio track"),
			"u_fail_video:video": errs.ErrInternalServer.WrapMsg("sfu error"),
		},
	}
	srv := newSecServer(store, rtcFake)

	resp, err := srv.OperateRoomAllStream(ctxWithOpUser("co_1"), &pbmeeting.OperateRoomAllStreamReq{
		MeetingID:         "m_3",
		OperatorUserID:    "co_1",
		MicrophoneOnEntry: wrapperspb.Bool(false),
		CameraOnEntry:     wrapperspb.Bool(false),
	})
	if err != nil {
		t.Fatalf("OperateRoomAllStream failed: %v", err)
	}
	if !strings.Contains(strings.Join(resp.StreamNotExistUserIDList, ","), "u_no_audio") {
		t.Fatalf("expected u_no_audio in StreamNotExistUserIDList, got %v", resp.StreamNotExistUserIDList)
	}
	if !strings.Contains(strings.Join(resp.FailedUserIDList, ","), "u_fail_video") {
		t.Fatalf("expected u_fail_video in FailedUserIDList, got %v", resp.FailedUserIDList)
	}
	if len(rtcFake.sentSystemMsgs) != 1 {
		t.Fatalf("expected 1 broadcast message, got %d", len(rtcFake.sentSystemMsgs))
	}
	ops := rtcFake.sentSystemMsgs[0].GetStreamOperateData().GetOperation()
	if len(ops) != 1 || ops[0].UserID != "host_1" {
		t.Fatalf("expected failed/missing users excluded from broadcast operations, got %+v", ops)
	}
}

func TestCustomRepeatAndMissingMeetingInfo(t *testing.T) {
	s := &meetingServer{}
	ctx := ctxWithOpUser("host")
	if _, err := s.BookMeeting(ctx, &pbmeeting.BookMeetingReq{}); err == nil {
		t.Fatal("missing booking body")
	}
	if _, err := s.CreateImmediateMeeting(ctx, &pbmeeting.CreateImmediateMeetingReq{}); err == nil {
		t.Fatal("missing create body")
	}
	for _, r := range []model.MeetingInfo{{Interval: 0, UintType: constant.UnitTypeDay}, {Interval: -1, UintType: constant.UnitTypeDay}, {Interval: 1, UintType: "unknown"}, {Interval: 1, UintType: constant.UnitTypeDay, RepeatDayOfWeek: []int32{7}}} {
		r.TimeZone = "UTC"
		r.RepeatType = constant.RepeatCustom
		r.ScheduledTime = time.Now().Add(-time.Hour).Unix()
		if s.nextMeetingTimestamp(ctx, &r) != 0 || s.IsTodayNeedMeeting(ctx, &r) {
			t.Fatalf("invalid rule accepted: %+v", r)
		}
	}
	today := int32(time.Now().UTC().Weekday())
	r := model.MeetingInfo{TimeZone: "UTC", RepeatType: constant.RepeatCustom, Interval: 1, UintType: constant.UnitTypeWeek, RepeatDayOfWeek: []int32{today}}
	if !s.IsTodayNeedMeeting(ctx, &r) {
		t.Fatal("custom weekday missed")
	}
}

type mixedCatalogRTC struct {
	*secMeetingRtc
	rooms []*lklivekit.Room
}

func (r mixedCatalogRTC) GetAllRooms(context.Context) ([]*lklivekit.Room, error) { return r.rooms, nil }
func TestCatalogSkipsOnlyRoomWithoutOwner(t *testing.T) {
	store := &secMeetingStorage{meetings: map[string]*model.MeetingInfo{}}
	for _, id := range []string{"broken", "healthy"} {
		store.meetings[id] = &model.MeetingInfo{MeetingID: id, CreatorUserID: "host_1", Status: constant.InProgress}
	}
	r := &secMeetingRtc{}
	srv := newSecServer(store, r)
	meta := &pbmeeting.MeetingMetadata{Detail: &pbmeeting.MeetingInfoSetting{Info: &pbmeeting.MeetingInfo{SystemGenerated: &pbmeeting.SystemGeneratedMeetingInfo{MeetingID: "healthy"}, CreatorDefinedMeeting: &pbmeeting.CreatorDefinedMeetingInfo{HostUserID: "host_1"}}}}
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	srv.meetingRtc = mixedCatalogRTC{r, []*lklivekit.Room{{Name: "broken"}, {Name: "healthy", Metadata: string(raw)}}}
	rows, err := srv.getHostedInProgressMeetings(context.Background(), "host_1")
	if err != nil || len(rows) != 1 || rows[0].Info.SystemGenerated.MeetingID != "healthy" {
		t.Fatal("unrelated room blocked catalog", err)
	}
}

func TestUpdateMeetingSettingsForwardCompatibility(t *testing.T) {
	const id = "future"
	info := &model.MeetingInfo{MeetingID: id, CreatorUserID: "host_1", Status: constant.Scheduled,
		Setting: `{"lockMeeting":true,"videoMirroring":true,"future":{"nested":[9007199254740993,null]},"extra":false}`}
	store := &secMeetingStorage{meetings: map[string]*model.MeetingInfo{id: info}}
	srv := newSecServer(store, &secMeetingRtc{})
	ctx := ctxWithOpUser("host_1")
	req := &pbmeeting.UpdateMeetingRequest{MeetingID: id, UpdatingUserID: "host_1", LockMeeting: wrapperspb.Bool(false)}
	if _, err := srv.UpdateMeeting(ctx, req); err != nil {
		t.Fatal(err)
	}
	stored := store.meetings[id]
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stored.Setting), &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["future"]) != `{"nested":[9007199254740993,null]}` || string(fields["extra"]) != "false" || string(fields["lockMeeting"]) != "false" {
		t.Fatal("lost unknown fields or false patch")
	}
	detail, err := srv.getMeetingDetailSetting(ctx, stored)
	if err != nil || detail.Setting.LockMeeting || !detail.Setting.VideoMirroring {
		t.Fatalf("invalid settings after read: %v", err)
	}
	batch, err := srv.getMeetingDetailSettingBatch(ctx, stored, map[string]*pbuser.UserInfo{"host_1": {UserID: "host_1"}})
	if err != nil || batch.Setting.LockMeeting || !batch.Setting.VideoMirroring {
		t.Fatalf("invalid batch read: %v", err)
	}
	req.Title = wrapperspb.String("must not commit")
	for _, bad := range []string{`{"lockMeeting":"wrong"}`, "null", "{", "[]", `{"lockMeeting":true}{}`} {
		stored.Setting = bad
		if _, err := srv.UpdateMeeting(ctx, req); err == nil || store.meetings[id].Title != "" || store.meetings[id].Setting != bad {
			t.Fatal("invalid settings caused partial update")
		}
	}
}

func TestSecurity_SetPersonalMeetingSettings_PerTrackAndNilDetail(t *testing.T) {
	ctx := ctxWithOpUser("host_1")

	t.Run("mute_microphone_only_keeps_camera_untouched", func(t *testing.T) {
		store := &secMeetingStorage{meetings: map[string]*model.MeetingInfo{
			"m_track": {MeetingID: "m_track", CreatorUserID: "host_1", Status: constant.InProgress},
		}}
		rtcFake := &secMeetingRtc{
			roomExists: true,
			roomMeta: &pbmeeting.MeetingMetadata{
				Detail: &pbmeeting.MeetingInfoSetting{
					Info: &pbmeeting.MeetingInfo{
						SystemGenerated:       &pbmeeting.SystemGeneratedMeetingInfo{MeetingID: "m_track", CreatorUserID: "host_1"},
						CreatorDefinedMeeting: &pbmeeting.CreatorDefinedMeetingInfo{HostUserID: "host_1"},
					},
					Setting: &pbmeeting.MeetingSetting{
						CanParticipantsEnableCamera:     true,
						CanParticipantsUnmuteMicrophone: true,
					},
				},
			},
		}
		srv := newSecServer(store, rtcFake)
		if _, err := srv.SetPersonalMeetingSettings(ctx, &pbmeeting.SetPersonalMeetingSettingsReq{
			MeetingID:         "m_track",
			UserID:            "guest_1",
			MicrophoneOnEntry: wrapperspb.Bool(false),
		}); err != nil {
			t.Fatalf("SetPersonalMeetingSettings failed: %v", err)
		}
		if !slices.Equal(rtcFake.toggleCalls, []string{"guest_1:audio:true"}) {
			t.Fatalf("expected only audio mute toggle, got %v", rtcFake.toggleCalls)
		}
		if len(rtcFake.sentSystemMsgs) != 1 {
			t.Fatalf("expected 1 stream operate notification, got %d", len(rtcFake.sentSystemMsgs))
		}
		op := rtcFake.sentSystemMsgs[0].GetStreamOperateData().GetOperation()[0]
		if op.GetCameraOnEntry() != nil || op.GetMicrophoneOnEntry() == nil || op.GetMicrophoneOnEntry().Value {
			t.Fatalf("unexpected stream operate payload: %+v", op)
		}
	})

	t.Run("allow_microphone_only_does_not_disable_camera", func(t *testing.T) {
		store := &secMeetingStorage{meetings: map[string]*model.MeetingInfo{
			"m_track": {MeetingID: "m_track", CreatorUserID: "host_1", Status: constant.InProgress},
		}}
		rtcFake := &secMeetingRtc{
			roomExists: true,
			roomMeta: &pbmeeting.MeetingMetadata{
				Detail: &pbmeeting.MeetingInfoSetting{
					Info: &pbmeeting.MeetingInfo{
						SystemGenerated:       &pbmeeting.SystemGeneratedMeetingInfo{MeetingID: "m_track", CreatorUserID: "host_1"},
						CreatorDefinedMeeting: &pbmeeting.CreatorDefinedMeetingInfo{HostUserID: "host_1"},
					},
					Setting: &pbmeeting.MeetingSetting{
						CanParticipantsEnableCamera:     true,
						CanParticipantsUnmuteMicrophone: true,
					},
				},
			},
		}
		srv := newSecServer(store, rtcFake)
		if _, err := srv.SetPersonalMeetingSettings(ctx, &pbmeeting.SetPersonalMeetingSettingsReq{
			MeetingID:         "m_track",
			UserID:            "guest_1",
			MicrophoneOnEntry: wrapperspb.Bool(true),
		}); err != nil {
			t.Fatalf("SetPersonalMeetingSettings failed: %v", err)
		}
		if len(rtcFake.toggleCalls) != 0 {
			t.Fatalf("expected no track mute when requesting mic on under permissive policy, got %v", rtcFake.toggleCalls)
		}

		// When room policy disallows unmuting mic (still allowing camera), requesting mic on only mutes audio.
		rtcFake.roomMeta.Detail.Setting.CanParticipantsUnmuteMicrophone = false
		if _, err := srv.SetPersonalMeetingSettings(ctx, &pbmeeting.SetPersonalMeetingSettingsReq{
			MeetingID:         "m_track",
			UserID:            "guest_1",
			MicrophoneOnEntry: wrapperspb.Bool(true),
		}); err != nil {
			t.Fatalf("SetPersonalMeetingSettings under restricted mic policy failed: %v", err)
		}
		if !slices.Equal(rtcFake.toggleCalls, []string{"guest_1:audio:true"}) {
			t.Fatalf("expected only audio enforced without touching video, got %v", rtcFake.toggleCalls)
		}
	})

	t.Run("missing_detail_and_limit_setting_do_not_panic", func(t *testing.T) {
		store := &secMeetingStorage{meetings: map[string]*model.MeetingInfo{
			"m_nil_detail": {MeetingID: "m_nil_detail", CreatorUserID: "host_1", Status: constant.InProgress},
		}}
		rtcFake := &secMeetingRtc{
			roomExists: true,
			roomMeta: &pbmeeting.MeetingMetadata{
				Detail: nil,
				PersonalData: []*pbmeeting.PersonalData{
					{UserID: "guest_1", LimitSetting: nil},
				},
			},
		}
		srv := newSecServer(store, rtcFake)
		if _, err := srv.SetPersonalMeetingSettings(ctx, &pbmeeting.SetPersonalMeetingSettingsReq{
			MeetingID:         "m_nil_detail",
			UserID:            "guest_1",
			CameraOnEntry:     wrapperspb.Bool(true),
			MicrophoneOnEntry: wrapperspb.Bool(false),
		}); err != nil {
			t.Fatalf("SetPersonalMeetingSettings with nil Detail failed: %v", err)
		}
		if !slices.Equal(rtcFake.toggleCalls, []string{"guest_1:video:true", "guest_1:audio:true"}) {
			t.Fatalf("expected nil setting defaults to enforce mute on requested tracks without panic, got %v", rtcFake.toggleCalls)
		}
		if !rtcFake.roomMeta.PersonalData[0].LimitSetting.CameraOnEntry || rtcFake.roomMeta.PersonalData[0].LimitSetting.MicrophoneOnEntry {
			t.Fatalf("unexpected updated limit setting: %+v", rtcFake.roomMeta.PersonalData[0].LimitSetting)
		}
	})
}
