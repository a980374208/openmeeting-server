package livekit

import (
	"context"
	"encoding/json"
	"github.com/golang-jwt/jwt/v4"
	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/livekit"
	lksdk "github.com/livekit/server-sdk-go"
	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/openmeeting-server/pkg/rtc"
	"github.com/openimsdk/protocol/openmeeting/meeting"
	"github.com/openimsdk/tools/errs"
	"github.com/openimsdk/tools/log"
	"github.com/twitchtv/twirp"
	"google.golang.org/protobuf/proto"
	"strings"
	"sync/atomic"
	"time"
)

func NewLiveKit(conf *config.RTC) rtc.MeetingRtc { return newLiveKit(conf) }

func newLiveKit(conf *config.RTC) *LiveKit {
	return &LiveKit{
		index:      0,
		conf:       conf,
		roomClient: lksdk.NewRoomServiceClient(conf.InnerURL, conf.ApiKey, conf.ApiSecret),
	}
}

func (x *LiveKit) joinTokenTTL() time.Duration {
	if x != nil && x.conf != nil && x.conf.JoinTokenExpireSeconds > 0 {
		return time.Duration(x.conf.JoinTokenExpireSeconds) * time.Second
	}
	return 6 * time.Hour
}

func (x *LiveKit) emptyTimeoutSeconds() uint32 {
	if x != nil && x.conf != nil && x.conf.EmptyTimeoutSeconds > 0 {
		return x.conf.EmptyTimeoutSeconds
	}
	return 300
}

func (x *LiveKit) GetJoinToken(ctx context.Context, roomID, identity string, metadata *meeting.ParticipantMetaData, isListener bool) (string, string, error) {
	return x.getJoinToken(ctx, roomID, identity, metadata, isListener, nil)
}

func (x *LiveKit) getJoinToken(ctx context.Context, roomID, identity string, metadata *meeting.ParticipantMetaData, isListener bool, invitedVersion *string) (string, string, error) {
	generation, err := x.admissionGeneration(ctx, roomID, identity, invitedVersion, false)
	if err != nil {
		return "", "", err
	}
	allow, deny := true, false
	grant := &auth.VideoGrant{Room: roomID, RoomJoin: true, CanPublish: &allow, CanSubscribe: &allow, CanPublishData: &allow, CanUpdateOwnMetadata: &deny, Hidden: isListener}
	name := "participant-name"
	var meta []byte
	if metadata != nil {
		meta, err = json.Marshal(metadata)
		if err != nil {
			return "", "", err
		}
		if metadata.UserInfo != nil && strings.TrimSpace(metadata.UserInfo.Nickname) != "" {
			name = strings.TrimSpace(metadata.UserInfo.Nickname)
		}
	}
	if generation == "" {
		signed, err := auth.NewAccessToken(x.conf.ApiKey, x.conf.ApiSecret).AddGrant(grant).
			SetName(name).SetIdentity(identity).SetMetadata(string(meta)).SetValidFor(x.joinTokenTTL()).ToJWT()
		return signed, x.getLiveURL(), err
	}
	now := time.Now()
	claims := signalClaims{RegisteredClaims: jwt.RegisteredClaims{Issuer: x.conf.ApiKey, Subject: identity, NotBefore: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(x.joinTokenTTL()))}, Video: grant, Name: name, Metadata: string(meta), Attributes: map[string]string{admissionAttribute: generation}}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(x.conf.ApiSecret))
	return signed, x.getLiveURL(), err
}

func (x *LiveKit) CreateRoom(ctx context.Context, meetingID, identify string, roomMetaData *meeting.MeetingMetadata, participantMetaData *meeting.ParticipantMetaData) (sID, token, liveUrl string, err error) {
	return x.createRoom(ctx, meetingID, identify, roomMetaData, participantMetaData)
}

func sanitizeRoomMetadataInput(roomMetaData any) any {
	meta, ok := roomMetaData.(*meeting.MeetingMetadata)
	if !ok || meta == nil {
		return roomMetaData
	}
	cloned, ok := proto.Clone(meta).(*meeting.MeetingMetadata)
	if !ok || cloned == nil {
		return roomMetaData
	}
	if cloned.Detail != nil && cloned.Detail.Info != nil && cloned.Detail.Info.CreatorDefinedMeeting != nil {
		cloned.Detail.Info.CreatorDefinedMeeting.Password = ""
	}
	return cloned
}

func (x *LiveKit) createRoom(ctx context.Context, meetingID, identify string, roomMetaData any, participantMetaData *meeting.ParticipantMetaData) (sID, token, liveUrl string, err error) {
	req := &livekit.CreateRoomRequest{
		Name:            meetingID,
		EmptyTimeout:    x.emptyTimeoutSeconds(),
		MaxParticipants: 10000,
	}
	if roomMetaData != nil {
		sanitized := sanitizeRoomMetadataInput(roomMetaData)
		bytes, err := json.Marshal(&sanitized)
		if err != nil {
			return "", "", "", errs.Wrap(err)
		}
		req.Metadata = string(bytes)
	}
	room, err := x.roomClient.CreateRoom(ctx, req)
	if err != nil {
		log.ZError(ctx, "Marshal failed", err)
		return "", "", "", errs.WrapMsg(err, "create livekit room failed, meetingID", meetingID)
	}
	token, liveUrl, err = x.GetJoinToken(ctx, meetingID, identify, participantMetaData, false)
	if err != nil {
		// The creator can now distinguish an uncreated room from a partial creation.
		return room.Sid, "", "", errs.WrapMsg(err, "get join token failed, meetingID:", meetingID)
	}

	return room.Sid, token, liveUrl, nil
}

func (x *LiveKit) getLiveURL() string {
	if x == nil || x.conf == nil || len(x.conf.URL) == 0 {
		return ""
	}
	if len(x.conf.URL) == 1 {
		return x.conf.URL[0]
	}
	return x.conf.URL[(atomic.AddUint64(&x.index, 1)-1)%uint64(len(x.conf.URL))]
}

func (x *LiveKit) RoomIsExist(ctx context.Context, meetingID string) (string, error) {
	roomsResp, err := x.roomClient.ListRooms(ctx, &livekit.ListRoomsRequest{Names: []string{meetingID}})
	if err != nil {
		return "", errs.WrapMsg(err, "list room failed, meetingID:", meetingID)
	}
	if len(roomsResp.Rooms) > 0 {
		return roomsResp.Rooms[0].GetSid(), nil
	}
	return "", errs.ErrRecordNotFound.WrapMsg("roomIsNotExist meetingID: ", meetingID)
}

func (x *LiveKit) GetAllRooms(ctx context.Context) ([]*livekit.Room, error) {
	roomsResp, err := x.roomClient.ListRooms(ctx, &livekit.ListRoomsRequest{})
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return roomsResp.Rooms, nil
}

func (x *LiveKit) GetRoom(ctx context.Context, roomID string) (*livekit.Room, error) {
	roomsResp, err := x.roomClient.ListRooms(ctx, &livekit.ListRoomsRequest{Names: []string{roomID}})
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if len(roomsResp.Rooms) == 0 {
		return nil, errs.ErrRecordNotFound.WrapMsg("not found room", "roomID", roomID)
	}
	return roomsResp.Rooms[0], nil
}

func (x *LiveKit) GetRoomData(ctx context.Context, roomID string) (*meeting.MeetingMetadata, error) {
	resp, err := x.roomClient.ListRooms(ctx, &livekit.ListRoomsRequest{Names: []string{roomID}})
	if err != nil {
		log.ZError(ctx, "list room error", err)
		return nil, errs.WrapMsg(err, "list room error")
	}

	if len(resp.Rooms) == 0 {
		log.ZError(ctx, "not found room", errs.ErrRecordNotFound.WrapMsg("roomIsNotExist"))
		return nil, errs.ErrRecordNotFound.WrapMsg("roomIsNotExist")
	}
	var metaData meeting.MeetingMetadata
	if resp.Rooms[0].Metadata == "" {
		log.ZError(ctx, "meta data not init", errs.ErrRecordNotFound.WrapMsg("meta data not init"))
		return nil, errs.ErrRecordNotFound.WrapMsg("meta data not init")
	}

	if err := json.Unmarshal([]byte(resp.Rooms[0].Metadata), &metaData); err != nil {
		log.ZError(ctx, "Unmarshal failed roomId:", err)
		return nil, errs.WrapMsg(err, "Unmarshal failed roomId:", roomID)
	}
	return &metaData, nil
}

func (x *LiveKit) UpdateMetaData(ctx context.Context, updateData *meeting.MeetingMetadata) error {
	meetingID := updateData.Detail.Info.SystemGenerated.MeetingID
	sanitized := sanitizeRoomMetadataInput(updateData)
	bytes, err := json.Marshal(&sanitized)
	if err != nil {
		return errs.Wrap(err)
	}
	_, err = x.roomClient.UpdateRoomMetadata(ctx, &livekit.UpdateRoomMetadataRequest{
		Room:     meetingID,
		Metadata: string(bytes),
	})

	if err != nil {
		return errs.WrapMsg(err, "update room meta data failed, meetingID: ", meetingID)
	}
	return nil
}

func (x *LiveKit) CloseRoom(ctx context.Context, roomID string) error {
	_, err := x.roomClient.DeleteRoom(ctx, &livekit.DeleteRoomRequest{
		Room: roomID,
	})
	if err != nil && !x.IsNotFound(err) {
		return errs.WrapMsg(err, "delete livekit room failed, meetingID", roomID)
	}
	return nil
}

func (x *LiveKit) RemoveParticipant(ctx context.Context, roomID, userID string) error {
	_, err := x.roomClient.RemoveParticipant(ctx, &livekit.RoomParticipantIdentity{Room: roomID, Identity: userID})
	if err != nil && !x.IsNotFound(err) {
		return errs.WrapMsg(err, "remove participant failed, meetingID: ", roomID, "userID: ", userID)
	}
	return nil
}

func (x *LiveKit) IsNotFound(err error) bool {
	err = errs.Unwrap(err)
	if err == nil {
		return false
	}
	errCode, ok := err.(interface{ Code() twirp.ErrorCode })
	return ok && errCode.Code() == twirp.NotFound
}

func (x *LiveKit) ToggleMimeStream(ctx context.Context, roomID, userID, mineType string, mute bool) error {
	participant, err := x.roomClient.GetParticipant(ctx, &livekit.RoomParticipantIdentity{Room: roomID, Identity: userID})
	if err != nil {
		if x.IsNotFound(err) {
			return errs.ErrRecordNotFound.WrapMsg("participant not found", "roomID", roomID, "userID", userID)
		}
		return errs.WrapMsg(err, "get room participant failed")
	}
	kind := strings.ToLower(strings.TrimSpace(mineType))
	var targetSids []string
	for _, track := range participant.GetTracks() {
		if track == nil || track.GetSid() == "" {
			continue
		}
		matched := false
		switch kind {
		case "audio":
			matched = track.GetType() == livekit.TrackType_AUDIO ||
				strings.Contains(strings.ToLower(track.GetMimeType()), "audio")
		case "video":
			matched = (track.GetType() == livekit.TrackType_VIDEO && track.GetSource() != livekit.TrackSource_SCREEN_SHARE) ||
				(strings.Contains(strings.ToLower(track.GetMimeType()), "video") && track.GetSource() != livekit.TrackSource_SCREEN_SHARE)
		default:
			matched = kind != "" && strings.Contains(strings.ToLower(track.GetMimeType()), kind)
		}
		if matched {
			targetSids = append(targetSids, track.GetSid())
		}
	}
	if len(targetSids) == 0 {
		return errs.ErrRecordNotFound.WrapMsg("track not found", "mimeType", mineType)
	}
	for _, sid := range targetSids {
		if _, err := x.roomClient.MutePublishedTrack(ctx, &livekit.MuteRoomTrackRequest{
			Room:     roomID,
			Identity: userID,
			TrackSid: sid,
			Muted:    mute,
		}); err != nil {
			if x.IsNotFound(err) {
				return errs.ErrRecordNotFound.WrapMsg("track not found", "trackSid", sid)
			}
			return errs.WrapMsg(err, "mute published track failed")
		}
	}
	return nil
}

func (x *LiveKit) SendRoomData(ctx context.Context, roomID string, userIDList *[]string, sendData *meeting.NotifyMeetingData) error {
	//marshal := jsonpb.Marshaler{}
	//sendMsg, err := marshal.MarshalToString(sendData)
	//if err != nil {
	//	return errs.WrapMsg(err, "marshal send data failed")
	//}
	sendMsg, err := proto.Marshal(sendData)
	if err != nil {
		return errs.WrapMsg(err, "marshal send data failed")
	}
	log.ZDebug(ctx, "send room data after marshal", "sendMsg:", sendMsg)
	topic := "system"
	req := &livekit.SendDataRequest{
		Room:  roomID,
		Data:  sendMsg,
		Topic: &topic,
	}
	if userIDList != nil {
		req.DestinationIdentities = *userIDList
	}

	if _, err := x.roomClient.SendData(ctx, req); err != nil {
		return errs.WrapMsg(err, "send room data failed")
	}
	return nil
}

func (x *LiveKit) ListParticipants(ctx context.Context, roomID string) ([]*livekit.ParticipantInfo, error) {
	respListParticipants, err := x.roomClient.ListParticipants(ctx, &livekit.ListParticipantsRequest{Room: roomID})
	if err != nil {
		if x.IsNotFound(err) {
			return nil, errs.ErrRecordNotFound.WrapMsg("room not found", "roomID", roomID)
		}
		return nil, errs.WrapMsg(err, "list participants failed")
	}
	return respListParticipants.GetParticipants(), nil
}

func (x *LiveKit) GetParticipantUserIDs(ctx context.Context, roomID string) ([]string, error) {
	resp, err := x.roomClient.ListParticipants(ctx, &livekit.ListParticipantsRequest{Room: roomID})
	if err != nil {
		return nil, errs.WrapMsg(err, "list participants failed")
	}
	userIDs := make([]string, 0, len(resp.Participants))
	for _, v := range resp.Participants {
		userIDs = append(userIDs, v.Identity)
	}
	return userIDs, nil
}

func (x *LiveKit) GetParticipantMetaData(ctx context.Context, roomID, userID string) (*meeting.ParticipantMetaData, error) {
	var metaData meeting.ParticipantMetaData
	participantList, err := x.ListParticipants(ctx, roomID)
	if err != nil {
		return nil, errs.WrapMsg(err, "get participant data failed")
	}
	for _, one := range participantList {
		if one.Identity == userID {
			if err := json.Unmarshal([]byte(one.Metadata), &metaData); err != nil {
				log.ZError(ctx, "Unmarshal failed roomId:", err)
				return nil, errs.WrapMsg(err, "Unmarshal participant meta data failed userID:", userID)
			}
			return &metaData, nil
		}
	}
	return nil, errs.ErrRecordNotFound.WrapMsg("not found participant", userID)
}

func (x *LiveKit) UpdateParticipantData(ctx context.Context, data *meeting.ParticipantMetaData, roomID, userID string) error {
	bytes, err := json.Marshal(data)
	if err != nil {
		log.ZError(ctx, "json.Marshal failed", err)
		return errs.WrapMsg(err, "json marshall failed")
	}
	_, err = x.roomClient.UpdateParticipant(ctx, &livekit.UpdateParticipantRequest{
		Room:     roomID,
		Identity: userID,
		Metadata: string(bytes),
		Name:     data.UserInfo.Nickname,
	})
	if err != nil {
		return errs.WrapMsg(err, "update participant data failed")
	}
	return nil
}
