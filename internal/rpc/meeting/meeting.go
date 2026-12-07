package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"strconv"
	"strings"

	"github.com/golang/protobuf/jsonpb"
	"github.com/openimsdk/openmeeting-server/pkg/common"
	"github.com/openimsdk/openmeeting-server/pkg/common/constant"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	sysConstant "github.com/openimsdk/protocol/constant"
	pbmeeting "github.com/openimsdk/protocol/openmeeting/meeting"
	"github.com/openimsdk/tools/errs"
	"github.com/openimsdk/tools/log"
)

// The stored value belongs to the room. Older documents have no policy.
func createdRoomPolicy(ctx context.Context) *bool {
	md, _ := metadata.FromIncomingContext(ctx)
	values := md.Get("cohavora-create-e2ee")
	if len(values) != 1 || (values[0] != "true" && values[0] != "false") {
		return nil
	}
	required := values[0] == "true"
	return &required
}

func reportRoomPolicy(ctx context.Context, info *model.MeetingInfo) {
	if info.E2EERequired != nil {
		_ = grpc.SetHeader(ctx, metadata.Pairs("cohavora-room-e2ee", strconv.FormatBool(*info.E2EERequired)))
	}
}

func extractMeetingLockSetting(dbInfo *model.MeetingInfo, metaData *pbmeeting.MeetingMetadata) bool {
	if metaData != nil && metaData.Detail != nil && metaData.Detail.Setting != nil {
		return metaData.Detail.Setting.LockMeeting
	}
	if dbInfo != nil && dbInfo.Setting != "" {
		var setting pbmeeting.MeetingSetting
		unMarshal := jsonpb.Unmarshaler{AllowUnknownFields: true}
		if err := unMarshal.Unmarshal(strings.NewReader(dbInfo.Setting), &setting); err == nil {
			return setting.LockMeeting
		}
	}
	return false
}

func (s *meetingServer) checkJoinAdmission(ctx context.Context, dbInfo *model.MeetingInfo, metaData *pbmeeting.MeetingMetadata, userID, password string) error {
	if dbInfo == nil {
		return errs.ErrRecordNotFound.WrapMsg("meeting not found")
	}
	if dbInfo.Status == constant.Completed && dbInfo.RepeatType == "" {
		return servererrs.ErrMeetingAlreadyCompleted.WrapMsg("meeting has already completed")
	}
	if s.isMeetingHostOrCoHost(metaData, dbInfo.CreatorUserID, userID) {
		return nil
	}
	locked := extractMeetingLockSetting(dbInfo, metaData)
	if locked && !s.hasInviteAdmission(ctx, dbInfo, userID, true) {
		return servererrs.ErrMeetingAuthCheck.WrapMsg("meeting is locked")
	}
	if dbInfo.Password != "" && password != dbInfo.Password && !s.hasInviteAdmission(ctx, dbInfo, userID, locked) {
		return servererrs.ErrMeetingPasswordNotMatch.WrapMsg("meeting password not match, please check and try again!")
	}
	return nil
}

func mergeUniqueStrings(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, item := range a {
		if _, ok := seen[item]; !ok {
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	for _, item := range b {
		if _, ok := seen[item]; !ok {
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	return out
}

// BookMeeting Implement the MeetingServiceServer interface
func (s *meetingServer) BookMeeting(ctx context.Context, req *pbmeeting.BookMeetingReq) (*pbmeeting.BookMeetingResp, error) {
	resp := &pbmeeting.BookMeetingResp{}
	creatorID, err := resolveAuthenticatedUserID(ctx, req.CreatorUserID)
	if err != nil {
		return resp, err
	}
	if creatorID == "" {
		return resp, errs.ErrArgs.WrapMsg("creatorUserID is required")
	}
	req.CreatorUserID = creatorID
	meetingDBInfo, err := s.generateMeetingDBData4Booking(ctx, req)
	if err != nil {
		return resp, errs.WrapMsg(err, "generate meeting data failed")
	}
	meetingDBInfo.E2EERequired = createdRoomPolicy(ctx)
	metaData, err := s.generateMeetingMetaData(ctx, meetingDBInfo)
	if err != nil {
		return resp, errs.WrapMsg(err, "generate meeting meta data failed")
	}

	err = s.meetingStorageHandler.Create(ctx, []*model.MeetingInfo{meetingDBInfo})
	if err != nil {
		return resp, err
	}
	resp.Detail = metaData.Detail
	return resp, nil
}

func (s *meetingServer) CreateImmediateMeeting(ctx context.Context, req *pbmeeting.CreateImmediateMeetingReq) (*pbmeeting.CreateImmediateMeetingResp, error) {
	resp := &pbmeeting.CreateImmediateMeetingResp{}
	creatorID, err := resolveAuthenticatedUserID(ctx, req.CreatorUserID)
	if err != nil {
		return resp, err
	}
	if creatorID == "" {
		return resp, errs.ErrArgs.WrapMsg("creatorUserID is required")
	}
	req.CreatorUserID = creatorID

	return s.createImmediateMeeting(ctx, req, createdRoomPolicy(ctx))
}

// Called after the public entry authenticated the creator, or after an accepted
// direct call identified the creator from the stored call session.
func (s *meetingServer) createImmediateMeeting(ctx context.Context, req *pbmeeting.CreateImmediateMeetingReq, required *bool) (*pbmeeting.CreateImmediateMeetingResp, error) {
	resp := &pbmeeting.CreateImmediateMeetingResp{}
	inMeeting, err := s.checkUserInMeeting(ctx, req.CreatorUserID)
	if err != nil {
		return resp, errs.WrapMsg(err, "create meeting failed")
	}
	if inMeeting {
		return resp, servererrs.ErrMeetingUserLimit.WrapMsg("user already in meeting")
	}

	userInfo, err := s.userRpc.GetUserInfo(ctx, req.CreatorUserID)
	if err != nil {
		return resp, errs.WrapMsg(err, "get user info failed")
	}

	meetingDBInfo, err := s.generateMeetingDBData4Create(ctx, req)
	if err != nil {
		return resp, errs.WrapMsg(err, "generate meeting data failed")
	}

	meetingDBInfo.E2EERequired = required
	metaData, err := s.generateMeetingMetaData4Create(ctx, req, meetingDBInfo)
	if err != nil {
		return resp, errs.WrapMsg(err, "generate meeting meta data failed")
	}
	participantMetaData := s.generateParticipantMetaData(userInfo)

	_, token, liveUrl, err := s.meetingRtc.CreateRoom(ctx, meetingDBInfo.MeetingID, req.CreatorUserID, metaData, participantMetaData, s.userRpc)
	if err != nil {
		return resp, err
	}

	err = s.meetingStorageHandler.Create(ctx, []*model.MeetingInfo{meetingDBInfo})
	if err != nil {
		return resp, err
	}

	// create meeting meta data
	if err := s.meetingRtc.UpdateMetaData(ctx, metaData); err != nil {
		return resp, err
	}
	if s.eventHub != nil {
		_ = s.eventHub.SetUserInMeeting(ctx, req.CreatorUserID, meetingDBInfo.MeetingID)
	}

	reportRoomPolicy(ctx, meetingDBInfo)
	resp.Detail = metaData.Detail
	resp.LiveKit = &pbmeeting.LiveKit{
		Token: token,
		Url:   liveUrl,
	}
	return resp, nil
}

func (s *meetingServer) JoinMeeting(ctx context.Context, req *pbmeeting.JoinMeetingReq) (*pbmeeting.JoinMeetingResp, error) {
	resp := &pbmeeting.JoinMeetingResp{}
	userID, err := resolveAuthenticatedUserID(ctx, req.UserID)
	if err != nil {
		return resp, err
	}
	if userID == "" {
		return resp, errs.ErrArgs.WrapMsg("userID is required")
	}
	req.UserID = userID

	userInfo, err := s.userRpc.GetUserInfo(ctx, req.UserID)
	if err != nil {
		return resp, errs.WrapMsg(err, "get user info failed")
	}

	dbInfo, err := s.meetingStorageHandler.TakeWithError(ctx, req.MeetingID)
	if err != nil {
		return resp, errs.WrapMsg(err, "get meeting data failed")
	}
	reportRoomPolicy(ctx, dbInfo)

	inMeeting, err := s.checkUserInMeeting(ctx, req.UserID)
	if err != nil {
		return resp, errs.WrapMsg(err, "join meeting failed")
	}
	if inMeeting {
		return resp, servererrs.ErrMeetingUserLimit.WrapMsg("user already in meeting")
	}

	room, err := s.meetingRtc.GetRoom(ctx, req.MeetingID)
	metaData := &pbmeeting.MeetingMetadata{}
	if err != nil {
		if !errors.Is(err, errs.ErrRecordNotFound) {
			return resp, errs.WrapMsg(err, "get room failed", "roomID", req.MeetingID)
		}

		if !s.checkCanStartMeeting(dbInfo) {
			return resp, servererrs.ErrMeetingAlreadyCompleted.WrapMsg("can not start meeting, check failed", "roomID", req.MeetingID)
		}
		if admErr := s.checkJoinAdmission(ctx, dbInfo, nil, req.UserID, req.Password); admErr != nil {
			return resp, admErr
		}
		// for those need repeat booking meeting, create new rooms
		metaData, err = s.generateMeetingMetaData(ctx, dbInfo)
		if err != nil {
			return resp, errs.WrapMsg(err, "generate meeting meta data failed")
		}
		if req.UserID != dbInfo.CreatorUserID {
			metaData.PersonalData = append(metaData.PersonalData, s.generateDefaultPersonalData(req.UserID))
		}
		participantMetaData := s.generateParticipantMetaData(userInfo)
		if ps, listErr := s.meetingRtc.ListParticipants(ctx, req.MeetingID); listErr == nil {
			for _, p := range ps {
				if p.Identity == req.UserID {
					participantMetaData = nil
					break
				}
			}
		}
		_, token, liveUrl, err := s.meetingRtc.CreateRoom(ctx, dbInfo.MeetingID, userInfo.UserID, metaData, participantMetaData, s.userRpc)
		if err != nil {
			return resp, err
		}

		if s.eventHub != nil {
			_ = s.eventHub.SetUserInMeeting(ctx, req.UserID, dbInfo.MeetingID)
		}
		resp.LiveKit = &pbmeeting.LiveKit{
			Token: token,
			Url:   liveUrl,
		}
		return resp, nil
	}
	if room != nil {
		if room.Metadata == "" {
			metaData, err = s.generateMeetingMetaData(ctx, dbInfo)
			if err != nil {
				return resp, errs.WrapMsg(err, "generate meeting meta data failed")
			}
		} else {
			if err := json.Unmarshal([]byte(room.Metadata), metaData); err != nil {
				log.ZError(ctx, "Unmarshal failed roomId:", err)
				return nil, errs.WrapMsg(err, "Unmarshal failed roomId:", "roomID", req.MeetingID)
			}
		}
	}

	if admErr := s.checkJoinAdmission(ctx, dbInfo, metaData, req.UserID, req.Password); admErr != nil {
		return resp, admErr
	}

	metaData.Detail.Info.SystemGenerated.MeetingID = req.MeetingID
	participantMetaData := s.generateParticipantMetaData(userInfo)
	token, liveUrl, err := s.meetingRtc.GetJoinToken(ctx, req.MeetingID, req.UserID, participantMetaData, false)
	if err != nil {
		return resp, errs.WrapMsg(err, "get join token failed")
	}

	// update meta data to liveKit
	found := false
	for _, personalData := range metaData.PersonalData {
		if personalData.UserID == req.UserID {
			found = true
			break
		}
	}
	if !found {
		personalData := s.generateDefaultPersonalData(req.UserID)
		metaData.PersonalData = append(metaData.PersonalData, personalData)
	}
	if err := s.meetingRtc.UpdateMetaData(ctx, metaData); err != nil {
		return resp, errs.WrapMsg(err, "update meta data failed")
	}
	if s.eventHub != nil {
		_ = s.eventHub.SetUserInMeeting(ctx, req.UserID, req.MeetingID)
	}
	resp.LiveKit = &pbmeeting.LiveKit{
		Token: token,
		Url:   liveUrl,
	}
	return resp, nil
}

func (s *meetingServer) GetMeetingToken(ctx context.Context, req *pbmeeting.GetMeetingTokenReq) (*pbmeeting.GetMeetingTokenResp, error) {
	resp := &pbmeeting.GetMeetingTokenResp{}
	userID, err := resolveAuthenticatedUserID(ctx, req.UserID)
	if err != nil {
		return resp, err
	}
	if userID == "" {
		return resp, errs.ErrArgs.WrapMsg("userID is required")
	}
	req.UserID = userID

	if s.meetingStorageHandler == nil {
		return resp, servererrs.ErrInternalServer.WrapMsg("meeting storage unavailable")
	}
	dbInfo, err := s.meetingStorageHandler.TakeWithError(ctx, req.MeetingID)
	if err != nil {
		return resp, errs.WrapMsg(err, "get meeting data failed")
	}
	reportRoomPolicy(ctx, dbInfo)
	if dbInfo.Status == constant.Completed && dbInfo.RepeatType == "" {
		return resp, servererrs.ErrMeetingAlreadyCompleted.WrapMsg("meeting has already completed")
	}

	metaData, _ := s.meetingRtc.GetRoomData(ctx, req.MeetingID)
	admitted := s.isMeetingHostOrCoHost(metaData, dbInfo.CreatorUserID, req.UserID)
	if !admitted {
		if member, mErr := s.isActiveMeetingMember(ctx, req.MeetingID, metaData, dbInfo.CreatorUserID, req.UserID); mErr == nil && member {
			admitted = true
		}
	}
	if !admitted && s.eventHub != nil {
		if cachedRoomID, gErr := s.eventHub.GetUserInMeeting(ctx, req.UserID); gErr == nil && cachedRoomID == req.MeetingID {
			admitted = true
		}
	}
	if !admitted {
		locked := extractMeetingLockSetting(dbInfo, metaData)
		if s.hasInviteAdmission(ctx, dbInfo, req.UserID, locked) {
			admitted = true
		}
	}
	if !admitted {
		return resp, servererrs.ErrMeetingAuthCheck.WrapMsg("user is not admitted to this meeting")
	}

	userInfo, err := s.userRpc.GetUserInfo(ctx, req.UserID)
	if err != nil {
		return resp, errs.WrapMsg(err, "get user info failed")
	}

	participantMetaData := s.generateParticipantMetaData(userInfo)

	token, liveUrl, err := s.meetingRtc.GetJoinToken(ctx, req.MeetingID, req.UserID, participantMetaData, false)
	if err != nil {
		return resp, err
	}

	resp.MeetingID = req.MeetingID
	resp.LiveKit = &pbmeeting.LiveKit{
		Token: token,
		Url:   liveUrl,
	}
	return resp, nil
}

func (s *meetingServer) LeaveMeeting(ctx context.Context, req *pbmeeting.LeaveMeetingReq) (*pbmeeting.LeaveMeetingResp, error) {
	resp := &pbmeeting.LeaveMeetingResp{}
	userID, err := resolveAuthenticatedUserID(ctx, req.UserID)
	if err != nil {
		return resp, err
	}
	if userID == "" {
		return resp, errs.ErrArgs.WrapMsg("userID is required")
	}
	req.UserID = userID

	if err := s.meetingRtc.RemoveParticipant(ctx, req.MeetingID, req.UserID); err != nil {
		return resp, err
	}
	if s.eventHub != nil {
		_ = s.eventHub.ClearUserInMeeting(ctx, req.UserID, req.MeetingID)
	}

	return resp, nil
}

func (s *meetingServer) EndMeeting(ctx context.Context, req *pbmeeting.EndMeetingReq) (*pbmeeting.EndMeetingResp, error) {
	resp := &pbmeeting.EndMeetingResp{}
	userID, err := resolveAuthenticatedUserID(ctx, req.UserID)
	if err != nil {
		return resp, err
	}
	if userID == "" {
		return resp, errs.ErrArgs.WrapMsg("userID is required")
	}
	req.UserID = userID

	dbInfo, err := s.meetingStorageHandler.TakeWithError(ctx, req.MeetingID)
	if err != nil {
		return resp, errs.WrapMsg(err, "get meeting data failed")
	}

	hostUserID := dbInfo.CreatorUserID
	metaData, err := s.meetingRtc.GetRoomData(ctx, req.MeetingID)
	if err != nil {
		log.ZDebug(ctx, "get room failed still can end meeting", "roomID", req.MeetingID)
	} else if metaData != nil && metaData.Detail != nil && metaData.Detail.Info != nil && metaData.Detail.Info.CreatorDefinedMeeting != nil {
		hostUserID = metaData.Detail.Info.CreatorDefinedMeeting.HostUserID
	}
	if !s.checkAuthPermission(dbInfo.CreatorUserID, hostUserID, req.UserID) {
		return resp, servererrs.ErrMeetingAuthCheck.WrapMsg("user did not have permission to end somebody's meeting")
	}
	// change status to completed
	status := constant.Completed
	// if we have next meeting schedule
	if s.nextMeetingTimestamp(ctx, dbInfo) > 0 {
		status = constant.Scheduled
	}

	updateData := map[string]any{
		"status": status,
	}
	participantIDs, _ := s.meetingRtc.GetParticipantUserIDs(ctx, req.MeetingID)
	if err := s.meetingRtc.CloseRoom(ctx, req.MeetingID); err != nil {
		return resp, err
	}
	if s.eventHub != nil {
		for _, uid := range participantIDs {
			_ = s.eventHub.ClearUserInMeeting(ctx, uid, req.MeetingID)
		}
		_ = s.eventHub.ClearUserInMeeting(ctx, req.UserID, req.MeetingID)
	}
	if req.EndType == pbmeeting.MeetingEndType_EndType {
		if err := s.meetingStorageHandler.Update(ctx, req.MeetingID, updateData); err != nil {
			return resp, err
		}
	} else if req.EndType == pbmeeting.MeetingEndType_CancelType {
		if err := s.meetingStorageHandler.Delete(ctx, req.MeetingID); err != nil {
			return resp, err
		}
	} else {
		return resp, errs.ErrArgs.WrapMsg("not support for this end type", "type:", req.EndType)
	}

	return resp, nil
}

func (s *meetingServer) GetMeetings(ctx context.Context, req *pbmeeting.GetMeetingsReq) (*pbmeeting.GetMeetingsResp, error) {
	resp := &pbmeeting.GetMeetingsResp{}
	userID, err := resolveAuthenticatedUserID(ctx, req.UserID)
	if err != nil {
		return resp, err
	}
	if userID == "" {
		return resp, errs.ErrArgs.WrapMsg("userID is required")
	}
	req.UserID = userID
	s.refreshMeetingStatus(ctx)

	// A meeting's creator is immutable. Only the ongoing catalog follows the
	// current host; booked and completed meetings remain with their creator.
	var creatorStatuses []string
	includeInProgress := false
	for _, status := range req.Status {
		if status == constant.InProgress {
			includeInProgress = true
		} else {
			creatorStatuses = append(creatorStatuses, status)
		}
	}
	var meetingDetails []*pbmeeting.MeetingInfoSetting
	if includeInProgress {
		ongoing, err := s.getHostedInProgressMeetings(ctx, req.UserID)
		if err != nil {
			return resp, err
		}
		meetingDetails = append(meetingDetails, ongoing...)
		// Also include ongoing meetings where req.UserID is an invitee.
		if invitedOngoing, iErr := s.meetingStorageHandler.FindByStatus(ctx, []string{constant.InProgress}, req.UserID); iErr == nil {
			for _, meeting := range invitedOngoing {
				if meeting.CreatorUserID == req.UserID {
					continue
				}
				if detailSetting, dErr := s.getMeetingDetailSetting(ctx, meeting); dErr == nil {
					if !isUserHostOrCoHostInDetail(detailSetting, meeting.CreatorUserID, req.UserID) &&
						detailSetting.Info != nil && detailSetting.Info.CreatorDefinedMeeting != nil {
						detailSetting.Info.CreatorDefinedMeeting.Password = ""
					}
					meetingDetails = append(meetingDetails, detailSetting)
				}
			}
		}
	}
	if len(creatorStatuses) > 0 {
		meetings, err := s.meetingStorageHandler.FindByStatus(ctx, creatorStatuses, req.UserID)
		if err != nil {
			return resp, err
		}
		for _, meeting := range meetings {
			detailSetting, err := s.getMeetingDetailSetting(ctx, meeting)
			if err != nil {
				continue
			}
			meetingDetails = append(meetingDetails, detailSetting)
		}
	}
	// A meeting can end between the ongoing snapshot and the creator query.
	// Keep the later record without returning duplicate identities.
	indices := make(map[string]int)
	for _, detail := range meetingDetails {
		id := detail.Info.SystemGenerated.MeetingID
		if index, exists := indices[id]; exists {
			resp.MeetingDetails[index] = detail
		} else {
			indices[id] = len(resp.MeetingDetails)
			resp.MeetingDetails = append(resp.MeetingDetails, detail)
		}
	}
	return resp, nil
}

func isUserHostOrCoHostInDetail(detail *pbmeeting.MeetingInfoSetting, dbCreatorUserID, userID string) bool {
	if userID == "" {
		return false
	}
	if dbCreatorUserID != "" && userID == dbCreatorUserID {
		return true
	}
	if detail != nil && detail.Info != nil && detail.Info.CreatorDefinedMeeting != nil {
		if detail.Info.CreatorDefinedMeeting.HostUserID == userID {
			return true
		}
		for _, coHost := range detail.Info.CreatorDefinedMeeting.CoHostUSerID {
			if coHost == userID {
				return true
			}
		}
	}
	return false
}

func (s *meetingServer) GetMeeting(ctx context.Context, req *pbmeeting.GetMeetingReq) (*pbmeeting.GetMeetingResp, error) {
	resp := &pbmeeting.GetMeetingResp{}
	opUserID, err := resolveAuthenticatedUserID(ctx, req.UserID)
	if err != nil {
		return resp, err
	}
	meetingDBInfo, err := s.meetingStorageHandler.TakeWithError(ctx, req.MeetingID)
	if err != nil {
		return resp, err
	}

	detailSetting, err := s.getMeetingDetailSetting(ctx, meetingDBInfo)
	if err != nil {
		return resp, err
	}
	if !isUserHostOrCoHostInDetail(detailSetting, meetingDBInfo.CreatorUserID, opUserID) &&
		detailSetting != nil && detailSetting.Info != nil && detailSetting.Info.CreatorDefinedMeeting != nil {
		detailSetting.Info.CreatorDefinedMeeting.Password = ""
	}
	resp.MeetingDetail = detailSetting
	return resp, nil
}

func (s *meetingServer) UpdateMeeting(ctx context.Context, req *pbmeeting.UpdateMeetingRequest) (*pbmeeting.UpdateMeetingResp, error) {
	resp := &pbmeeting.UpdateMeetingResp{}
	opUserID, err := resolveAuthenticatedUserID(ctx, req.UpdatingUserID)
	if err != nil {
		return resp, err
	}

	info, err := s.meetingStorageHandler.TakeWithError(ctx, req.MeetingID)
	if err != nil {
		return resp, err
	}

	if info.Status == constant.Completed {
		log.CInfo(ctx, "meeting is already completed, can not update anymore", "meetingID:", req.MeetingID)
		return resp, servererrs.ErrMeetingAlreadyCompleted.WrapMsg("meeting is already completed, can not update anymore")
	}

	metaData, err := s.meetingRtc.GetRoomData(ctx, req.MeetingID)
	if err != nil {
		//return resp, err
		log.CInfo(ctx, "not found room info in livekit", "meetingID:", req.MeetingID)
	}
	if opUserID == "" || !s.checkHostOrCoHostPermission(metaData, info.CreatorUserID, opUserID) {
		return resp, servererrs.ErrMeetingAuthCheck.WrapMsg("user did not have permission to update meeting")
	}

	updateData := s.getDBUpdateData(ctx, info, req)

	if len(*updateData) == 0 {
		log.ZDebug(ctx, "no need to update meeting", "meeting id", req.MeetingID)
		return resp, nil
	}
	log.ZDebug(ctx, "update data:", "updates", updateData)

	if err := s.meetingStorageHandler.Update(ctx, req.MeetingID, *updateData); err != nil {
		return resp, err
	}

	// do not get the metadata, then return successfully
	if metaData == nil {
		return resp, nil
	}

	// get the latest data from database and update metadata
	if err := s.updateMeetingMetaData(ctx, req.MeetingID, metaData); err != nil {
		return resp, err
	}
	return resp, nil
}

func (s *meetingServer) updateMeetingMetaData(ctx context.Context, meetingID string, metaData *pbmeeting.MeetingMetadata) error {
	info, err := s.meetingStorageHandler.TakeWithError(ctx, meetingID)
	if err != nil {
		return err
	}

	metaData.Detail, err = s.getMeetingDetailSetting(ctx, info)
	if err != nil {
		return err
	}
	if metaData.Detail != nil && metaData.Detail.Info != nil && metaData.Detail.Info.CreatorDefinedMeeting != nil {
		metaData.Detail.Info.CreatorDefinedMeeting.Password = ""
	}

	if err := s.meetingRtc.UpdateMetaData(ctx, metaData); err != nil {
		return err
	}

	return nil
}

func (s *meetingServer) GetPersonalMeetingSettings(ctx context.Context, req *pbmeeting.GetPersonalMeetingSettingsReq) (*pbmeeting.GetPersonalMeetingSettingsResp, error) {
	resp := &pbmeeting.GetPersonalMeetingSettingsResp{}
	opUserID, hasOp := getAuthenticatedOpUserID(ctx)
	if hasOp && req.UserID == "" {
		req.UserID = opUserID
	}
	metaData, err := s.meetingRtc.GetRoomData(ctx, req.MeetingID)
	if err != nil {
		return resp, err
	}
	if hasOp && opUserID != req.UserID {
		dbCreatorUserID := ""
		if s.meetingStorageHandler != nil {
			if dbInfo, dErr := s.meetingStorageHandler.TakeWithError(ctx, req.MeetingID); dErr == nil && dbInfo != nil {
				dbCreatorUserID = dbInfo.CreatorUserID
			}
		}
		if !s.checkHostOrCoHostPermission(metaData, dbCreatorUserID, opUserID) {
			return resp, servererrs.ErrMeetingAuthCheck.WrapMsg("do not have the permission to view other participant's setting")
		}
	}
	for _, personalData := range metaData.PersonalData {
		if personalData.GetUserID() == req.UserID {
			resp.Setting = personalData.PersonalSetting
			break
		}
	}
	return resp, nil
}

func (s *meetingServer) SetPersonalMeetingSettings(ctx context.Context, req *pbmeeting.SetPersonalMeetingSettingsReq) (*pbmeeting.SetPersonalMeetingSettingsResp, error) {
	resp := &pbmeeting.SetPersonalMeetingSettingsResp{}
	metaData, err := s.meetingRtc.GetRoomData(ctx, req.MeetingID)
	if err != nil {
		return resp, err
	}

	result, err := common.GetKeyFromContext(ctx, sysConstant.OpUserID)
	if err != nil {
		return resp, errs.WrapMsg(err, "get userid from context failed")
	}
	userID := result.(string)
	dbCreatorUserID := ""
	if s.meetingStorageHandler != nil {
		if dbInfo, dErr := s.meetingStorageHandler.TakeWithError(ctx, req.MeetingID); dErr == nil && dbInfo != nil {
			dbCreatorUserID = dbInfo.CreatorUserID
		}
	}
	// non host/co-host user can not change other people's personal setting
	if userID != req.UserID && !s.checkHostOrCoHostPermission(metaData, dbCreatorUserID, userID) {
		return resp, servererrs.ErrMeetingAuthCheck.WrapMsg("do not have the permission to change other participant's setting")
	}

	if userID == req.UserID {
		// user set personal setting
		if err := s.setSelfPersonalSetting(ctx, metaData, req); err != nil {
			return resp, errs.WrapMsg(err, "set self personal setting failed")
		}
		return resp, nil
	}
	// admin set participant setting
	if err := s.setParticipantPersonalSetting(ctx, metaData, req); err != nil {
		return resp, errs.WrapMsg(err, "set participant personal setting failed")
	}
	return resp, nil
}

func (s *meetingServer) OperateRoomAllStream(ctx context.Context, req *pbmeeting.OperateRoomAllStreamReq) (*pbmeeting.OperateRoomAllStreamResp, error) {
	resp := &pbmeeting.OperateRoomAllStreamResp{}
	opUserID, err := resolveAuthenticatedUserID(ctx, req.OperatorUserID)
	if err != nil {
		return resp, err
	}
	if opUserID == "" {
		return resp, errs.ErrArgs.WrapMsg("operatorUserID is required")
	}
	req.OperatorUserID = opUserID

	metaData, err := s.meetingRtc.GetRoomData(ctx, req.MeetingID)
	if err != nil {
		return resp, err
	}

	dbCreatorUserID := s.getCreatorUserID(metaData)
	if !s.checkHostOrCoHostPermission(metaData, dbCreatorUserID, req.OperatorUserID) {
		return resp, servererrs.ErrMeetingAuthCheck.WrapMsg("do not have the permission")
	}
	if req.MicrophoneOnEntry != nil {
		resp.StreamNotExistUserIDList, resp.FailedUserIDList, err = s.muteAllStream(ctx, req.MeetingID, audio, !req.MicrophoneOnEntry.Value)
		if err != nil {
			return resp, errs.WrapMsg(err, "operate room all microphone stream failed")
		}
	}

	if req.CameraOnEntry != nil {
		videoNotExist, videoFailed, vErr := s.muteAllStream(ctx, req.MeetingID, video, !req.CameraOnEntry.Value)
		if vErr != nil {
			return resp, errs.WrapMsg(vErr, "operate room all camera stream failed")
		}
		resp.StreamNotExistUserIDList = mergeUniqueStrings(resp.StreamNotExistUserIDList, videoNotExist)
		resp.FailedUserIDList = mergeUniqueStrings(resp.FailedUserIDList, videoFailed)
	}

	if err := s.broadcastStreamOperateData(ctx, req, resp.StreamNotExistUserIDList, resp.FailedUserIDList); err != nil {
		return resp, errs.WrapMsg(err, "send notification to all participant failed")
	}

	return resp, nil
}

// ModifyMeetingParticipantNickName modify meeting participant nickname
func (s *meetingServer) ModifyMeetingParticipantNickName(ctx context.Context, req *pbmeeting.ModifyMeetingParticipantNickNameReq) (*pbmeeting.ModifyMeetingParticipantNickNameResp, error) {
	resp := &pbmeeting.ModifyMeetingParticipantNickNameResp{}
	opUserID, err := resolveAuthenticatedUserID(ctx, req.UserID)
	if err != nil {
		return resp, err
	}
	if opUserID == "" {
		return resp, errs.ErrArgs.WrapMsg("userID is required")
	}
	req.UserID = opUserID

	metaData, err := s.meetingRtc.GetRoomData(ctx, req.MeetingID)
	if err != nil {
		return resp, errs.WrapMsg(err, "get room data failed", req.MeetingID)
	}
	// check permission
	creatorUserID := s.getCreatorUserID(metaData)
	if !s.checkHostOrCoHostPermission(metaData, creatorUserID, req.UserID) {
		return resp, servererrs.ErrMeetingAuthCheck.WrapMsg("user did not have permission to modify meeting participant's nickname")
	}
	participantMetaData, err := s.meetingRtc.GetParticipantMetaData(ctx, req.MeetingID, req.ParticipantUserID)
	if err != nil {
		return resp, errs.WrapMsg(err, "get participant data failed")
	}
	participantMetaData.UserInfo.Nickname = req.Nickname
	if err = s.meetingRtc.UpdateParticipantData(ctx, participantMetaData, req.MeetingID, req.ParticipantUserID); err != nil {
		return resp, errs.WrapMsg(err, "update participant data failed")
	}
	return resp, nil
}

// RemoveParticipants batch remove participant out of the meeting room
func (s *meetingServer) RemoveParticipants(ctx context.Context, req *pbmeeting.RemoveMeetingParticipantsReq) (*pbmeeting.RemoveMeetingParticipantsResp, error) {
	resp := &pbmeeting.RemoveMeetingParticipantsResp{}
	opUserID, err := resolveAuthenticatedUserID(ctx, req.UserID)
	if err != nil {
		return resp, err
	}
	if opUserID == "" {
		return resp, errs.ErrArgs.WrapMsg("userID is required")
	}
	req.UserID = opUserID

	metaData, err := s.meetingRtc.GetRoomData(ctx, req.MeetingID)
	if err != nil {
		return resp, errs.WrapMsg(err, "get room data failed", req.MeetingID)
	}
	creatorUserID := s.getCreatorUserID(metaData)
	// host or co-host can remove participant
	if !s.checkHostOrCoHostPermission(metaData, creatorUserID, req.UserID) {
		return resp, servererrs.ErrMeetingAuthCheck.WrapMsg("user did not have permission to remove participant out of the meeting")
	}
	var failedList []string
	var successList []string
	for _, one := range req.ParticipantUserIDs {
		if err = s.meetingRtc.RemoveParticipant(ctx, req.MeetingID, one); err != nil {
			log.ZError(ctx, "remove participant out of the meeting failed", err)
			failedList = append(failedList, one)
		} else {
			successList = append(successList, one)
		}
	}
	resp.FailedUserIDList = failedList
	resp.SuccessUserIDList = successList

	return resp, nil
}

// SetMeetingHostInfo modify host or co-host of the meeting room
func (s *meetingServer) SetMeetingHostInfo(ctx context.Context, req *pbmeeting.SetMeetingHostInfoReq) (*pbmeeting.SetMeetingHostInfoResp, error) {
	resp := &pbmeeting.SetMeetingHostInfoResp{}
	opUserID, err := resolveAuthenticatedUserID(ctx, req.UserID)
	if err != nil {
		return resp, err
	}
	if opUserID == "" {
		return resp, errs.ErrArgs.WrapMsg("userID is required")
	}
	req.UserID = opUserID

	metaData, err := s.meetingRtc.GetRoomData(ctx, req.MeetingID)
	if err != nil {
		return resp, errs.WrapMsg(err, "get room data failed", req.MeetingID)
	}
	hostUserID := s.getHostUserID(metaData)
	creatorUserID := s.getCreatorUserID(metaData)
	// check permission only host/creator can modify host or co-host info
	if !s.checkAuthPermission(creatorUserID, hostUserID, req.UserID) {
		return resp, servererrs.ErrMeetingAuthCheck.WrapMsg("user did not have permission to set host info of the meeting")
	}
	if req.HostUserID != nil {
		metaData.Detail.Info.CreatorDefinedMeeting.HostUserID = req.HostUserID.Value
		if err := s.sendMeetingHostData2Client(ctx, req.MeetingID, req.UserID, req.HostUserID.Value, constant.HostTypeHost); err != nil {
			return resp, errs.ErrArgs.WrapMsg("notify host info to participant failed")
		}
	}
	if req.CoHostUserIDs != nil {
		metaData.Detail.Info.CreatorDefinedMeeting.CoHostUSerID = s.mergeAndUnique(
			metaData.Detail.Info.CreatorDefinedMeeting.CoHostUSerID, req.CoHostUserIDs)

		for _, one := range req.CoHostUserIDs {
			if err := s.sendMeetingHostData2Client(ctx, req.MeetingID, req.UserID, one, constant.HostTypeCoHost); err != nil {
				return resp, errs.ErrArgs.WrapMsg("notify host info to participant failed")
			}
		}
	}
	if err := s.meetingRtc.UpdateMetaData(ctx, metaData); err != nil {
		return resp, errs.WrapMsg(err, "update meta data failed")
	}
	return resp, nil
}

func (s *meetingServer) CleanPreviousMeetings(ctx context.Context, req *pbmeeting.CleanPreviousMeetingsReq) (*pbmeeting.CleanPreviousMeetingsResp, error) {
	resp := &pbmeeting.CleanPreviousMeetingsResp{}

	if req.UserID != "" && (req.ReasonCode == int32(pbmeeting.KickOffReason_Logout) ||
		req.ReasonCode == int32(pbmeeting.KickOffReason_DuplicatedLogin)) {
		s.clearUserPushTokens(ctx, req.UserID)
	}

	rooms, err := s.meetingRtc.GetAllRooms(ctx)
	if err != nil {
		log.ZError(ctx, "get all rooms error", err, "login and clean previous rooms", req.UserID)
		return resp, errs.WrapMsg(err, "get all rooms error", "login and clean previous rooms", req.UserID)
	}

	for _, room := range rooms {
		ps, err := s.meetingRtc.ListParticipants(ctx, room.Name)
		if err != nil {
			log.ZError(ctx, "list participant error", err, "login and clean previous rooms", room.Name, req.UserID)
		}
		for _, p := range ps {
			if p.Identity != req.UserID {
				continue
			}
			if err := s.notifyKickOffMeetingInfo2Client(ctx, room.Name, req.UserID, req.Reason, pbmeeting.KickOffReason(req.ReasonCode)); err != nil {
				log.ZError(ctx, "notify kickoff msg to client error", err, "login and clean previous rooms", room.Name, req.UserID)
			}
			if err := s.meetingRtc.RemoveParticipant(ctx, room.Name, req.UserID); err != nil {
				log.ZError(ctx, "remove participant error", err, "login and clean previous rooms", room.Name, req.UserID)
				continue
			}
			if s.eventHub != nil {
				_ = s.eventHub.ClearUserInMeeting(ctx, req.UserID, room.Name)
			}
		}
	}

	return resp, nil
}
