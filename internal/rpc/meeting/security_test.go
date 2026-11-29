package meeting

import (
	"context"
	"strings"
	"testing"
	"time"

	lklivekit "github.com/livekit/protocol/livekit"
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
func (r *secMeetingRtc) CreateRoom(_ context.Context, roomID, identify string, roomMetaData *pbmeeting.MeetingMetadata, _ *pbmeeting.ParticipantMetaData, _ *rpcclient.User) (string, string, string, error) {
	r.roomExists = true
	r.createdMeta = roomMetaData
	r.roomMeta = roomMetaData
	return "RM_" + roomID, "tok_" + identify, "wss://lk.test", nil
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
func (r *secMeetingRtc) ToggleMimeStream(_ context.Context, _, userID, mimeType string, _ bool) error {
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

	// 5. Locked room: even without password, non-host guest (and even booked invitee without active ticket) is blocked.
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

	// Active invite ticket penetrates lock.
	srv.grantInviteTicket(context.Background(), "m_locked", "inv_1")
	respTicket, err := srv.JoinMeeting(ctxWithOpUser("inv_1"), &pbmeeting.JoinMeetingReq{
		MeetingID: "m_locked",
		UserID:    "inv_1",
	})
	if err != nil || respTicket.LiveKit == nil || respTicket.LiveKit.Token == "" {
		t.Fatalf("invite ticket should penetrate locked room, got err=%v", err)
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

	// 4. After JoinMeeting admits guest_1 into PersonalData, GetMeetingToken succeeds.
	if _, err := srv.JoinMeeting(ctxWithOpUser("guest_1"), &pbmeeting.JoinMeetingReq{
		MeetingID: "m_1",
		UserID:    "guest_1",
		Password:  "p123456",
	}); err != nil {
		t.Fatalf("JoinMeeting failed: %v", err)
	}
	tokGuest, err := srv.GetMeetingToken(ctxWithOpUser("guest_1"), &pbmeeting.GetMeetingTokenReq{
		MeetingID: "m_1",
		UserID:    "guest_1",
	})
	if err != nil || tokGuest.LiveKit == nil || tokGuest.LiveKit.Token != "tok_guest_1" {
		t.Fatalf("admitted guest GetMeetingToken failed: %+v, err=%v", tokGuest, err)
	}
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
