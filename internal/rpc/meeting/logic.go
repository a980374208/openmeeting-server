package meeting

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	lklivekit "github.com/livekit/protocol/livekit"
	"github.com/openimsdk/openmeeting-server/pkg/common/constant"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	pbmeeting "github.com/openimsdk/protocol/openmeeting/meeting"
	"github.com/openimsdk/tools/errs"
	"github.com/openimsdk/tools/log"
	"github.com/openimsdk/tools/utils/stringutil"
	"github.com/openimsdk/tools/utils/timeutil"
)

const (
	video = "video"
	audio = "audio"
)

func (s *meetingServer) setSelfPersonalSetting(ctx context.Context, metaData *pbmeeting.MeetingMetadata, req *pbmeeting.SetPersonalMeetingSettingsReq) error {
	found := false
	var personalData *pbmeeting.PersonalData
	for _, one := range metaData.PersonalData {
		if one.GetUserID() == req.UserID {
			personalData = one
			found = true
			break
		}
	}
	needUpdate := true
	if found {
		if req.CameraOnEntry == nil && req.MicrophoneOnEntry == nil {
			needUpdate = false
		}
	}
	if !found {
		personalData = s.generateDefaultPersonalData(req.UserID)
	}
	if req.CameraOnEntry != nil {
		personalData.PersonalSetting.CameraOnEntry = req.CameraOnEntry.Value
	}
	if req.MicrophoneOnEntry != nil {
		personalData.PersonalSetting.MicrophoneOnEntry = req.MicrophoneOnEntry.Value
	}
	toggle := s.checkUserEnableCamera(metaData.Detail.Setting, personalData)
	if err := s.meetingRtc.ToggleMimeStream(ctx, req.MeetingID, req.UserID, video, !toggle); err != nil && !errs.ErrRecordNotFound.Is(err) {
		return errs.WrapMsg(err, "toggle camera stream failed")
	}

	toggle = s.checkUserEnableMicrophone(metaData.Detail.Setting, personalData)
	if err := s.meetingRtc.ToggleMimeStream(ctx, req.MeetingID, req.UserID, audio, !toggle); err != nil && !errs.ErrRecordNotFound.Is(err) {
		return errs.WrapMsg(err, "toggle microphone stream failed")
	}

	// judge whether user need to change or not
	if !found {
		metaData.PersonalData = append(metaData.PersonalData, personalData)
	}
	if !needUpdate {
		log.CInfo(ctx, "no need update meta data for set setting")
		// no need update
		return nil
	}
	if err := s.meetingRtc.UpdateMetaData(ctx, metaData); err != nil {
		return errs.WrapMsg(err, "update meta data failed")
	}

	return nil
}

// setParticipantPersonalSetting set setting
func (s *meetingServer) setParticipantPersonalSetting(ctx context.Context, metaData *pbmeeting.MeetingMetadata, req *pbmeeting.SetPersonalMeetingSettingsReq) error {
	found := false
	var personalData *pbmeeting.PersonalData
	for _, one := range metaData.PersonalData {
		if one.GetUserID() == req.UserID {
			personalData = one
			found = true
			break
		}
	}

	// judge whether user need to change or not
	needUpdate := true
	if found {
		if req.CameraOnEntry == nil && req.MicrophoneOnEntry == nil {
			needUpdate = false
		}
	}

	if !found {
		personalData = s.generateDefaultPersonalData(req.UserID)
	}
	if personalData.LimitSetting == nil {
		personalData.LimitSetting = &pbmeeting.PersonalMeetingSetting{}
	}
	if req.CameraOnEntry != nil {
		personalData.LimitSetting.CameraOnEntry = req.CameraOnEntry.Value
	}
	if req.MicrophoneOnEntry != nil {
		personalData.LimitSetting.MicrophoneOnEntry = req.MicrophoneOnEntry.Value
	}
	// Only enforce explicit restrictions and room policy on the selected track.
	// A request to enable capture needs local consent. PersonalSetting contains
	// join defaults, which may differ from the participant's live media state.
	if req.CameraOnEntry != nil && (!req.CameraOnEntry.Value || !metaData.GetDetail().GetSetting().GetCanParticipantsEnableCamera()) {
		if err := s.meetingRtc.ToggleMimeStream(ctx, req.MeetingID, req.UserID, video, true); err != nil && !errs.ErrRecordNotFound.Is(err) {
			return errs.WrapMsg(err, "toggle camera stream failed")
		}
	}
	if req.MicrophoneOnEntry != nil && (!req.MicrophoneOnEntry.Value || !metaData.GetDetail().GetSetting().GetCanParticipantsUnmuteMicrophone()) {
		if err := s.meetingRtc.ToggleMimeStream(ctx, req.MeetingID, req.UserID, audio, true); err != nil && !errs.ErrRecordNotFound.Is(err) {
			return errs.WrapMsg(err, "toggle microphone stream failed")
		}
	}

	if !found {
		metaData.PersonalData = append(metaData.PersonalData, personalData)
	}
	if !needUpdate {
		// no need to update
		log.CInfo(ctx, "no need update meta data for set setting")
		return nil
	}
	if err := s.meetingRtc.UpdateMetaData(ctx, metaData); err != nil {
		return errs.WrapMsg(err, "update meta data failed")
	}

	if err := s.sendStreamOperateData2Client(ctx, req.MeetingID, req.UserID, req.CameraOnEntry, req.MicrophoneOnEntry); err != nil {
		return errs.WrapMsg(err, "send data failed")
	}

	return nil
}

func (s *meetingServer) muteAllStream(ctx context.Context, roomID, streamType string, mute bool) (streamNotExistUserIDList []string, failedUserIDList []string, err error) {
	participants, err := s.meetingRtc.ListParticipants(ctx, roomID)
	if err != nil {
		return nil, nil, errs.WrapMsg(err, "get participant list failed")
	}
	for _, v := range participants {
		err := s.meetingRtc.ToggleMimeStream(ctx, roomID, v.Identity, streamType, mute)
		if err != nil {
			log.ZError(ctx, "muteAllStream failed", err)
			if errs.ErrRecordNotFound.Is(err) {
				streamNotExistUserIDList = append(streamNotExistUserIDList, v.Identity)
			} else {
				failedUserIDList = append(failedUserIDList, v.Identity)
			}
		}
	}
	return
}

func (s *meetingServer) refreshNonRepeatMeeting(ctx context.Context, info *model.MeetingInfo) map[string]any {
	updateData := map[string]any{}
	nowTimestamp, err := timeutil.GetTimestampByTimezone(info.TimeZone)
	if err != nil {
		return updateData
	}
	if info.StartTime+info.MeetingDuration < nowTimestamp {
		updateData["status"] = constant.Completed
	} else if info.StartTime <= nowTimestamp && info.StartTime+info.MeetingDuration >= nowTimestamp {
		if info.Status == constant.InProgress {
			return updateData
		}
		updateData["status"] = constant.InProgress
	}
	return updateData
}

func validCustomRepeat[D ~int32](interval int32, unit string, days []D) bool {
	if interval < 1 || (unit != constant.UnitTypeDay && unit != constant.UnitTypeWeek && unit != constant.UnitTypeMonth) {
		return false
	}
	for _, d := range days {
		if d < 0 || d > 6 {
			return false
		}
	}
	return true
}

func validRepeatRequest(r *pbmeeting.MeetingRepeatInfo) bool {
	if r == nil || r.RepeatType != constant.RepeatCustom {
		return true
	}
	return validCustomRepeat(r.Interval, r.UintType, r.RepeatDaysOfWeek)
}

func (s *meetingServer) IsTodayNeedMeeting(ctx context.Context, info *model.MeetingInfo) bool {
	currentTimestamp, err := timeutil.GetTimestampByTimezone(info.TimeZone)
	if err != nil {
		return false
	}
	switch info.RepeatType {
	case constant.RepeatDaily:
		// always return true
		return true
	case constant.RepeatWeekly:
		// judge the day is the same day
		sameDay, err := timeutil.IsSameWeekday(info.TimeZone, info.ScheduledTime)
		if err != nil {
			log.ZError(ctx, "error", err)
			return false
		}
		return sameDay
	case constant.RepeatMonth:
		// judge the day is the same day of one month
		sameDay, err := timeutil.IsSameDayOfMonth(info.TimeZone, info.ScheduledTime)
		if err != nil {
			log.ZError(ctx, "error", err)
			return false
		}
		return sameDay
	case constant.RepeatWeekDay:
		// judge the day is weekday
		return timeutil.IsWeekday(currentTimestamp)

	case constant.RepeatCustom:
		if !validCustomRepeat(info.Interval, info.UintType, info.RepeatDayOfWeek) {
			return false
		}
		// customize repeat days
		if len(info.RepeatDayOfWeek) > 0 {
			loc, err := time.LoadLocation(info.TimeZone)
			if err != nil {
				return false
			}
			return stringutil.IsContainInt32(int32(time.Unix(currentTimestamp, 0).In(loc).Weekday()), info.RepeatDayOfWeek)
		}
		return processIntervalType(ctx, info)
	default:
		return false
	}
}

func checkCycle(ctx context.Context, functions ...func() (bool, error)) bool {
	for _, fn := range functions {
		result, err := fn()
		if err != nil {
			log.ZError(ctx, "error", err)
			return false
		}
		// return true only when all functions return true
		if !result {
			return false
		}
	}
	return true
}

func checkNthMonthCycle(ctx context.Context, info *model.MeetingInfo) bool {
	return checkCycle(ctx,
		func() (bool, error) {
			return timeutil.IsNthMonthCycle(info.TimeZone, info.ScheduledTime, int(info.Interval))
		},
		func() (bool, error) {
			return timeutil.IsSameDayOfMonth(info.TimeZone, info.ScheduledTime)
		})
}

func checkNthWeekCycle(ctx context.Context, info *model.MeetingInfo) bool {
	return checkCycle(ctx,
		func() (bool, error) {
			return timeutil.IsNthWeekCycle(info.TimeZone, info.ScheduledTime, int(info.Interval))
		},
		func() (bool, error) {
			return timeutil.IsSameWeekday(info.TimeZone, info.ScheduledTime)
		})
}

func checkNthDayCycle(ctx context.Context, info *model.MeetingInfo) bool {
	return checkCycle(ctx,
		func() (bool, error) {
			return timeutil.IsNthDayCycle(info.TimeZone, info.ScheduledTime, int(info.Interval))
		})
}

func processIntervalType(ctx context.Context, info *model.MeetingInfo) bool {
	switch info.UintType {
	case constant.UnitTypeMonth:
		return checkNthMonthCycle(ctx, info)
	case constant.UnitTypeWeek:
		return checkNthWeekCycle(ctx, info)
	case constant.UnitTypeDay:
		return checkNthDayCycle(ctx, info)
	default:
		return false
	}
}

//func (s *meetingServer) refreshRepeatMeeting(ctx context.Context, info *model.MeetingInfo) map[string]any {
//	updateData := map[string]any{}
//	// get current timestamp
//	nowTimestamp := timeutil.GetCurrentTimestampBySecond()
//	if info.EndDate > 0 && info.EndDate < nowTimestamp {
//		updateData["status"] = constant.Completed
//		return updateData
//	}
//	// get days between start time and current time
//	// info.ScheduledTime + info.MeetingDuration
//	if info.RepeatTimes > 0 {
//		days, err := timeutil.DaysBetweenTimestamps(info.TimeZone, info.ScheduledTime+info.MeetingDuration)
//		if err != nil {
//			return updateData
//		}
//		if int32(days) > info.RepeatTimes {
//			updateData["status"] = constant.Completed
//		}
//		return updateData
//	}
//
//	if !s.IsTodayNeedMeeting(ctx, info) {
//		updateData["status"] = constant.Scheduled
//		return updateData
//	}
//
//	startTime := s.GetDayTimestamp(info.ScheduledTime)
//	now := s.GetDayTimestamp(nowTimestamp)
//	if startTime+info.MeetingDuration < now {
//		updateData["status"] = constant.Scheduled
//	} else if startTime+info.MeetingDuration < now && startTime > now {
//		if info.Status == constant.InProgress {
//			return updateData
//		}
//		updateData["status"] = constant.InProgress
//	}
//
//	return updateData
//}

func (s *meetingServer) refreshRepeatMeeting(ctx context.Context, info *model.MeetingInfo) map[string]any {
	updateData := map[string]any{}
	// get current timestamp
	nowTimestamp := timeutil.GetCurrentTimestampBySecond()
	if info.EndDate > 0 && info.EndDate < nowTimestamp {
		updateData["status"] = constant.Completed
		return updateData
	}

	if !s.IsTodayNeedMeeting(ctx, info) {
		updateData["status"] = constant.Scheduled
		nextTime := s.nextMeetingTimestamp(ctx, info)
		if nextTime == 0 {
			updateData["status"] = constant.Completed
		}
		return updateData
	}

	startTime := s.GetDayTimestamp(info.ScheduledTime)
	now := s.GetDayTimestamp(nowTimestamp)
	if startTime+info.MeetingDuration < now {
		updateData["status"] = constant.Scheduled
	} else if startTime <= now && startTime+info.MeetingDuration >= now {
		if info.Status == constant.InProgress {
			return updateData
		}
		updateData["status"] = constant.InProgress
	}

	return updateData
}

func (s *meetingServer) GetDayTimestamp(timestamp int64) int64 {
	return timestamp - timeutil.GetCurDayZeroTimestamp()
}

func (s *meetingServer) isValidDay(day time.Weekday, days []int32) bool {
	for _, d := range days {
		if int32(day) == d {
			return true
		}
	}
	return false
}

func (s *meetingServer) nextMeetingTimestamp(ctx context.Context, info *model.MeetingInfo) int64 {
	loc, err := time.LoadLocation(info.TimeZone)
	if err != nil {
		log.ZError(ctx, "load location failed", err, "timezone invalid", info.TimeZone)
		fmt.Println("Unable to parse timezone:", err)
		return 0
	}

	if info.ScheduledTime < 0 {
		return 0
	}
	if info.RepeatType == constant.RepeatCustom && !validCustomRepeat(info.Interval, info.UintType, info.RepeatDayOfWeek) {
		return 0
	}
	scheduledTime := time.Unix(info.ScheduledTime, 0).In(loc)
	now := time.Now().In(loc)

	if info.RepeatType == constant.NoneRepeat {
		if now.Before(scheduledTime) {
			return scheduledTime.Unix()
		}
		return 0
	}

	if info.EndDate > 0 && now.After(time.Unix(info.EndDate, 0).In(loc)) {
		return 0
	}

	var nextTime time.Time

	if now.After(scheduledTime) {
		switch info.RepeatType {
		case constant.RepeatDaily:
			for nextTime = scheduledTime; !now.Before(nextTime); nextTime = nextTime.AddDate(0, 0, 1) {
			}
		case constant.RepeatWeekly:
			for nextTime = scheduledTime; !now.Before(nextTime); nextTime = nextTime.AddDate(0, 0, 7) {
			}
		case constant.RepeatWeekDay:
			nextTime = scheduledTime
			for !now.Before(nextTime) || nextTime.Weekday() == time.Saturday || nextTime.Weekday() == time.Sunday {
				nextTime = nextTime.AddDate(0, 0, 1)
			}
		case constant.RepeatMonth:
			for nextTime = scheduledTime; !now.Before(nextTime); nextTime = nextTime.AddDate(0, 1, 0) {
			}
		case constant.RepeatCustom:
			nextTime = scheduledTime
			interval := int(info.Interval)
			for !now.Before(nextTime) {
				switch info.UintType {
				case constant.UnitTypeDay:
					nextTime = nextTime.AddDate(0, 0, interval)
				case constant.UnitTypeWeek:
					nextTime = nextTime.AddDate(0, 0, interval*7)
				case constant.UnitTypeMonth:
					nextTime = nextTime.AddDate(0, interval, 0)
				}
				if len(info.RepeatDayOfWeek) > 0 {
					for !s.isValidDay(nextTime.Weekday(), info.RepeatDayOfWeek) {
						nextTime = nextTime.AddDate(0, 0, 1)
					}
				}
			}
		}
	} else {
		nextTime = scheduledTime
	}

	if info.EndDate > 0 && nextTime.After(time.Unix(info.EndDate, 0).In(loc)) {
		return 0
	}

	return nextTime.Unix()
}

const (
	meetingPatrolInterval = 60 * time.Second
	meetingPatrolLockTTL  = 50 * time.Second
	meetingPatrolLockKey  = "om:meeting:patrol_lock"
	directCallSoloGrace   = int64(120)
	soloSinceKeyTTL       = 10 * time.Minute
)

func meetingSoloSinceKey(meetingID string) string {
	return "om:meeting:solo_since:" + meetingID
}

func isAgentParticipant(p *lklivekit.ParticipantInfo) bool {
	if p == nil {
		return true
	}
	if p.GetKind() == lklivekit.ParticipantInfo_AGENT {
		return true
	}
	id := strings.TrimSpace(p.Identity)
	return strings.HasPrefix(id, "lk-agent-") || strings.HasPrefix(id, "agent-") || strings.HasPrefix(id, "agent_")
}

func (s *meetingServer) countActiveHumanParticipants(ctx context.Context, roomID string) (int, error) {
	if s.meetingRtc == nil {
		return 0, nil
	}
	ps, err := s.meetingRtc.ListParticipants(ctx, roomID)
	if err != nil {
		if errs.ErrRecordNotFound.Is(err) {
			return 0, nil
		}
		return 0, err
	}
	count := 0
	for _, p := range ps {
		if !isAgentParticipant(p) {
			count++
		}
	}
	return count, nil
}

func (s *meetingServer) getOrSetSoloSince(ctx context.Context, meetingID string, nowSec int64) int64 {
	if s.rdb != nil {
		key := meetingSoloSinceKey(meetingID)
		ok, err := s.rdb.SetNX(ctx, key, strconv.FormatInt(nowSec, 10), soloSinceKeyTTL).Result()
		if err == nil {
			if ok {
				return nowSec
			}
			if raw, gErr := s.rdb.Get(ctx, key).Result(); gErr == nil {
				if ts, pErr := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); pErr == nil && ts > 0 {
					return ts
				}
			}
		}
	}
	s.soloMu.Lock()
	defer s.soloMu.Unlock()
	if s.soloSince == nil {
		s.soloSince = make(map[string]int64)
	}
	if prev, ok := s.soloSince[meetingID]; ok && prev > 0 {
		return prev
	}
	s.soloSince[meetingID] = nowSec
	return nowSec
}

func (s *meetingServer) clearSoloSince(ctx context.Context, meetingID string) {
	if s.rdb != nil {
		_ = s.rdb.Del(ctx, meetingSoloSinceKey(meetingID)).Err()
	}
	s.soloMu.Lock()
	if s.soloSince != nil {
		delete(s.soloSince, meetingID)
	}
	s.soloMu.Unlock()
}

func (s *meetingServer) shouldCloseMeetingAfterExpiry(ctx context.Context, info *model.MeetingInfo, nowSec int64) bool {
	if info == nil {
		return false
	}
	count, err := s.countActiveHumanParticipants(ctx, info.MeetingID)
	if err != nil {
		log.ZWarn(ctx, "skip closing expired meeting due to livekit query error", err, "meetingID", info.MeetingID)
		return false
	}
	if count == 0 {
		s.clearSoloSince(ctx, info.MeetingID)
		return true
	}
	if info.MeetingType == "direct_call" {
		if count >= 2 {
			s.clearSoloSince(ctx, info.MeetingID)
			return false
		}
		since := s.getOrSetSoloSince(ctx, info.MeetingID, nowSec)
		if nowSec-since >= directCallSoloGrace {
			s.clearSoloSince(ctx, info.MeetingID)
			return true
		}
		return false
	}
	// Normal scheduled/immediate meetings with >=1 active human remain alive.
	return false
}

func (s *meetingServer) runMeetingStatusPatrol(ctx context.Context) {
	ticker := time.NewTicker(meetingPatrolInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.rdb != nil {
				locked, err := s.rdb.SetNX(ctx, meetingPatrolLockKey, "1", meetingPatrolLockTTL).Result()
				if err != nil || !locked {
					continue
				}
			}
			patrolCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			s.refreshMeetingStatus(patrolCtx)
			cancel()
		}
	}
}

func (s *meetingServer) refreshMeetingStatus(ctx context.Context) {
	if s.meetingStorageHandler == nil {
		return
	}
	meetings, err := s.meetingStorageHandler.FindByStatus(ctx, []string{constant.InProgress, constant.Scheduled}, "")
	if err != nil {
		log.ZError(ctx, "find meetings failed", err)
		return
	}
	nowSec := time.Now().Unix()
	for _, one := range meetings {
		updateData := map[string]any{}
		if one.RepeatType == constant.NoneRepeat || one.RepeatType == "" {
			updateData = s.refreshNonRepeatMeeting(ctx, one)
		} else {
			updateData = s.refreshRepeatMeeting(ctx, one)
		}
		if len(updateData) > 0 {
			if updateData["status"] == constant.Completed {
				if !s.shouldCloseMeetingAfterExpiry(ctx, one, nowSec) {
					continue
				}
				if err := s.handleCompleteMeeting(ctx, one.MeetingID); err != nil {
					continue
				}
			}
			if err := s.meetingStorageHandler.Update(ctx, one.MeetingID, updateData); err != nil {
				log.ZError(ctx, "update meeting status failed", err)
			}
		}
	}
}

func (s *meetingServer) checkCanStartMeeting(info *model.MeetingInfo) bool {
	now := timeutil.GetCurrentTimestampBySecond()
	if info.RepeatType == "" && info.ScheduledTime+info.MeetingDuration < now {
		return false
	}
	return true
}

func (s *meetingServer) handleCompleteMeeting(ctx context.Context, meetingID string) error {
	if err := s.meetingRtc.CloseRoom(ctx, meetingID); err != nil {
		log.ZError(ctx, "handle complete meeting close room failed", err, "meetingID", meetingID)
		return err
	}
	return nil
}
