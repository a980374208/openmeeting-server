package cachekey

const (
	SessionKey             = "om:auth:sess:"
	UserEpochKey           = "om:auth:user_epoch:"
	RefreshGraceKey        = "om:auth:refresh_grace:"
	RefreshLockKey         = "om:auth:refresh_lock:"
	MeetingPatrolLockKey   = "om:meeting:patrol_lock"
	MeetingDirectSoloKey   = "om:meeting:direct_solo:"
	MeetingPartSessionKey  = "om:meeting:participant_session:"
)

func GetSessionKey(sessionID string) string {
	return SessionKey + sessionID
}

func GetUserEpochKey(userID string) string {
	return UserEpochKey + userID
}

func GetRefreshGraceKey(prevRtHash string) string {
	return RefreshGraceKey + prevRtHash
}

func GetRefreshLockKey(sessionID string) string {
	return RefreshLockKey + sessionID
}

func GetMeetingDirectSoloKey(meetingID string) string {
	return MeetingDirectSoloKey + meetingID
}

func GetMeetingPartSessionKey(meetingID, userID string) string {
	return MeetingPartSessionKey + meetingID + ":" + userID
}
