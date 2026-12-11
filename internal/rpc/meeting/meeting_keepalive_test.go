package meeting

import (
	"context"
	"errors"
	"testing"
	"time"

	lklivekit "github.com/livekit/protocol/livekit"
	"github.com/openimsdk/openmeeting-server/pkg/callrpc"
	"github.com/openimsdk/openmeeting-server/pkg/common/constant"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/push"
	pbmeeting "github.com/openimsdk/protocol/openmeeting/meeting"
	"github.com/openimsdk/tools/errs"
	"google.golang.org/grpc/metadata"
)

type keepaliveFakeRtc struct {
	secMeetingRtc
	listErr     error
	closedRooms []string
	removedIDs  []string
}

func (k *keepaliveFakeRtc) ListParticipants(_ context.Context, _ string) ([]*lklivekit.ParticipantInfo, error) {
	if k.listErr != nil {
		return nil, k.listErr
	}
	return k.participants, nil
}

func (k *keepaliveFakeRtc) CloseRoom(_ context.Context, roomID string) error {
	k.closedRooms = append(k.closedRooms, roomID)
	k.roomExists = false
	return nil
}

func (k *keepaliveFakeRtc) RemoveParticipant(_ context.Context, _ string, userID string) error {
	k.removedIDs = append(k.removedIDs, userID)
	return nil
}

func TestDirectCallKeepaliveBeyond1HourAndSoloCleanup(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Unix()
	store := &secMeetingStorage{
		meetings: map[string]*model.MeetingInfo{
			"910000001": {
				MeetingID:       "910000001",
				MeetingType:     "direct_call",
				Status:          constant.InProgress,
				StartTime:       now - 7200, // 2h ago, beyond MeetingDuration=3600
				ScheduledTime:   now - 7200,
				MeetingDuration: 3600,
				CreatorUserID:   "u_alice",
			},
		},
	}
	rtcFake := &keepaliveFakeRtc{
		secMeetingRtc: secMeetingRtc{
			roomExists: true,
			participants: []*lklivekit.ParticipantInfo{
				{Identity: "u_alice"},
				{Identity: "u_bob"},
				{Identity: "lk-agent-transcriber", Kind: lklivekit.ParticipantInfo_AGENT},
			},
		},
	}
	srv := &meetingServer{
		meetingStorageHandler: store,
		meetingRtc:            rtcFake,
		soloSince:             make(map[string]int64),
	}

	// 1. Both participants active past 1h -> never closed or marked completed.
	srv.refreshMeetingStatus(ctx)
	if len(rtcFake.closedRooms) != 0 || store.meetings["910000001"].Status != constant.InProgress {
		t.Fatalf("expected active 2-person direct call preserved past 1h, closed=%v status=%s", rtcFake.closedRooms, store.meetings["910000001"].Status)
	}

	// 2. LiveKit temporary query error -> fail-safe, keep alive.
	rtcFake.listErr = errors.New("livekit rpc timeout")
	srv.refreshMeetingStatus(ctx)
	if len(rtcFake.closedRooms) != 0 || store.meetings["910000001"].Status != constant.InProgress {
		t.Fatalf("expected fail-safe keepalive on LiveKit error")
	}
	rtcFake.listErr = nil

	// 3. Only 1 human + 1 agent left -> grace 120s starts, not closed immediately.
	rtcFake.participants = []*lklivekit.ParticipantInfo{
		{Identity: "u_alice"},
		{Identity: "lk-agent-transcriber", Kind: lklivekit.ParticipantInfo_AGENT},
	}
	srv.refreshMeetingStatus(ctx)
	if len(rtcFake.closedRooms) != 0 || store.meetings["910000001"].Status != constant.InProgress {
		t.Fatalf("expected solo direct call inside 120s grace to remain alive")
	}

	// 4. Advance solo_since past 120s -> closes room and marks Completed.
	srv.soloMu.Lock()
	srv.soloSince["910000001"] = now - 130
	srv.soloMu.Unlock()
	srv.refreshMeetingStatus(ctx)
	if len(rtcFake.closedRooms) != 1 || rtcFake.closedRooms[0] != "910000001" || store.meetings["910000001"].Status != constant.Completed {
		t.Fatalf("expected solo direct call past 120s to close and complete, closed=%v status=%s", rtcFake.closedRooms, store.meetings["910000001"].Status)
	}
}

func TestExpiredMissingRoomCompletes(t *testing.T) {
	const meetingID = "910000002"
	store := &secMeetingStorage{meetings: map[string]*model.MeetingInfo{
		meetingID: {
			MeetingID:       meetingID,
			Status:          constant.InProgress,
			StartTime:       time.Now().Unix() - 120,
			MeetingDuration: 60,
		},
	}}
	rtc := &keepaliveFakeRtc{listErr: errs.ErrRecordNotFound}
	srv := &meetingServer{
		meetingStorageHandler: store,
		meetingRtc:            rtc,
	}
	srv.refreshMeetingStatus(context.Background())
	if store.meetings[meetingID].Status != constant.Completed || len(rtc.closedRooms) != 1 {
		t.Fatalf("missing room should complete: status=%v close calls=%v", store.meetings[meetingID].Status, rtc.closedRooms)
	}
}

func TestCleanPreviousMeetingsPreservesCrossDevicePushTokens(t *testing.T) {
	pushStore := newMemPushTokenStore()
	_ = pushStore.Upsert(context.Background(), &model.PushDeviceToken{
		UserID:   "u_alice",
		DeviceID: "dev_win_old",
		Platform: push.PlatformIOS,
		Provider: push.ProviderFCM,
		Token:    "tok_win",
	})
	_ = pushStore.Upsert(context.Background(), &model.PushDeviceToken{
		UserID:   "u_alice",
		DeviceID: "dev_android_keep",
		Platform: push.PlatformAndroid,
		Provider: push.ProviderMiPush,
		Token:    "tok_and",
	})

	rtcFake := &keepaliveFakeRtc{
		secMeetingRtc: secMeetingRtc{roomExists: false},
	}
	srv := &meetingServer{
		meetingRtc:     rtcFake,
		pushTokenStore: pushStore,
	}

	inCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		"cohavora-target-device-ids", "dev_win_old",
		"cohavora-target-session-ids", "sess_win_old",
	))
	_, err := srv.CleanPreviousMeetings(inCtx, &pbmeeting.CleanPreviousMeetingsReq{
		UserID:     "u_alice",
		Reason:     "Duplicated Login",
		ReasonCode: int32(pbmeeting.KickOffReason_DuplicatedLogin),
	})
	if err != nil {
		t.Fatalf("CleanPreviousMeetings failed: %v", err)
	}
	remaining, _ := pushStore.FindByUserID(context.Background(), "u_alice")
	if len(remaining) != 1 || remaining[0].DeviceID != "dev_android_keep" {
		t.Fatalf("expected dev_android_keep preserved when kicking dev_win_old, got %+v", remaining)
	}
	_ = callrpc.CallModeDirect
}
