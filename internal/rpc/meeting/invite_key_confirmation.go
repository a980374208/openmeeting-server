package meeting

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/callrpc"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	goredis "github.com/redis/go-redis/v9"
)

func validInviteKeyMessage(encoded string) bool {
	if len(encoded) != 44 {
		return false
	}
	value, err := base64.StdEncoding.Strict().DecodeString(encoded)
	return err == nil && len(value) == 32
}

func (s *meetingServer) validateInviteKeyRoom(ctx context.Context, sess *callrpc.CallSessionDTO) error {
	if sess.KeyRoomSID == "" || s.meetingRtc == nil {
		return servererrs.ErrCallPermissionDenied.WrapMsg("key confirmation required")
	}
	room, err := s.meetingRtc.GetRoom(ctx, sess.MeetingID)
	if err != nil || room == nil || room.Sid != sess.KeyRoomSID {
		return servererrs.ErrCallNotFound.WrapMsg("meeting instance changed")
	}
	return nil
}

type inviteKeyState struct {
	callrpc.InviteKeyState
	CalleeSession string `json:"calleeSession"`
}

func (s *meetingServer) advanceInviteKeyConfirmation(
	ctx context.Context, sess *callrpc.CallSessionDTO, userID string, req *callrpc.AcceptCallReq,
) (*callrpc.AcceptCallResp, error) {
	denied := servererrs.ErrCallPermissionDenied.WrapMsg("key confirmation request denied")
	sid := extractMeetingMetaValue(ctx, "cohavora-session-id")
	if s.rdb == nil || sid == "" || sess.Mode != callrpc.CallModeMeetingInvite ||
		!sess.E2EERequired || !validInviteKeyMessage(sess.KeyOffer) {
		return nil, denied
	}
	isCaller := userID == sess.CallerUserID
	if isCaller {
		if callerSID, err := s.rdb.Get(ctx, s.callRedisKey("caller_session", sess.CallID)).Result(); err != nil || callerSID != sid {
			return nil, denied
		}
	} else if userID != sess.CalleeUserID {
		return nil, denied
	}

	key := s.callRedisKey("key_confirmation", sess.CallID)
	keySession := s.callRedisKey("session", sess.CallID)
	var result inviteKeyState
	update := func(tx *goredis.Tx) error {
		raw, err := tx.Get(ctx, keySession).Result()
		var current callrpc.CallSessionDTO
		if err != nil || json.Unmarshal([]byte(raw), &current) != nil ||
			current.State != callrpc.CallStateRinging || time.Now().UnixMilli() >= current.ExpiresAtMs {
			return servererrs.ErrCallAlreadyEnded.WrapMsg("invitation expired")
		}
		result = inviteKeyState{InviteKeyState: callrpc.InviteKeyState{Step: "offered"}}
		encoded, err := tx.Get(ctx, key).Result()
		if err == nil {
			if err := json.Unmarshal([]byte(encoded), &result); err != nil {
				return err
			}
		} else if err != goredis.Nil {
			return err
		}
		if !isCaller && result.CalleeSession != "" && result.CalleeSession != sid {
			return denied
		}
		switch req.KeyStep {
		case "status":
			return nil
		case "prove":
			if isCaller || result.Step != "offered" ||
				!validInviteKeyMessage(req.KeyMessage) || !validInviteKeyMessage(req.KeyProof) {
				return denied
			}
			result = inviteKeyState{InviteKeyState: callrpc.InviteKeyState{
				Step: "proved", Message: req.KeyMessage, Proof: req.KeyProof}, CalleeSession: sid}
		case "confirm", "deny":
			if !isCaller || result.Step != "proved" ||
				(req.KeyStep == "confirm" && !validInviteKeyMessage(req.KeyProof)) {
				return denied
			}
			result.InviteKeyState = callrpc.InviteKeyState{Step: "denied"}
			if req.KeyStep == "confirm" {
				result.InviteKeyState = callrpc.InviteKeyState{Step: "confirmed", Proof: req.KeyProof}
			}
		default:
			return denied
		}
		value, err := json.Marshal(result)
		if err != nil {
			return err
		}
		_, err = tx.TxPipelined(ctx, func(pipe goredis.Pipeliner) error {
			pipe.Set(ctx, key, value, callSessionHardTTL)
			return nil
		})
		return err
	}
	for i := 0; i < 3; i++ {
		err := s.rdb.Watch(ctx, update, keySession, key)
		if !errors.Is(err, goredis.TxFailedErr) {
			if err != nil {
				return nil, err
			}
			return &callrpc.AcceptCallResp{Session: *sess, KeyState: &result.InviteKeyState}, nil
		}
	}
	return nil, denied
}
