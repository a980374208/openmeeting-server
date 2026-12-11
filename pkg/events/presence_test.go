package events

import "testing"

func TestSynthesizePresencePriority(t *testing.T) {
	now := int64(1700000000000)

	// InMeeting overrides everything, even if WS connection dropped transiently.
	rec := SynthesizePresence("u1", false, PresenceAway, "room_1", now)
	if rec.Status != PresenceInMeeting || rec.MeetingID != "room_1" {
		t.Fatalf("expected in_meeting, got %+v", rec)
	}

	// Offline when no conn and no meeting.
	rec = SynthesizePresence("u1", false, PresenceOnline, "", now)
	if rec.Status != PresenceOffline || rec.MeetingID != "" {
		t.Fatalf("expected offline, got %+v", rec)
	}

	// Away when conn alive and manualState == away.
	rec = SynthesizePresence("u1", true, PresenceAway, "", now)
	if rec.Status != PresenceAway {
		t.Fatalf("expected away, got %+v", rec)
	}

	// Online default when conn alive.
	rec = SynthesizePresence("u1", true, "", "", now)
	if rec.Status != PresenceOnline {
		t.Fatalf("expected online, got %+v", rec)
	}
}

func TestSynthesizePresenceFromConnsMultiDevice(t *testing.T) {
	now := int64(1700000000000)

	// One away + one online -> effective online.
	rec := SynthesizePresenceFromConns("u1", map[string]string{
		"c1": `{"manualState":"away","updatedMs":1699999990000}`,
		"c2": `{"manualState":"online","updatedMs":1699999995000}`,
	}, "", now)
	if rec.Status != PresenceOnline {
		t.Fatalf("expected online when any device is online, got %+v", rec)
	}

	// Removing online conn leaves away conn -> effective away.
	rec = SynthesizePresenceFromConns("u1", map[string]string{
		"c1": `{"manualState":"away","updatedMs":1699999990000}`,
	}, "", now)
	if rec.Status != PresenceAway {
		t.Fatalf("expected away when only away conn remains, got %+v", rec)
	}

	// Expired zombie conn entry is ignored -> offline.
	rec = SynthesizePresenceFromConns("u1", map[string]string{
		"c_dead": `{"manualState":"online","updatedMs":1699999000000}`,
	}, "", now)
	if rec.Status != PresenceOffline {
		t.Fatalf("expected offline for stale zombie entry, got %+v", rec)
	}
}

func TestOnlineSessionIDsFromConnsFiltersStaleAndEmpty(t *testing.T) {
	now := int64(1700000000000)
	online := OnlineSessionIDsFromConns(map[string]string{
		"c_alive":  `{"sessionId":"sess_win","manualState":"online","updatedMs":1699999990000}`,
		"c_away":   `{"sessionId":"sess_ohos","manualState":"away","updatedMs":1699999985000}`,
		"c_dead":   `{"sessionId":"sess_stale","manualState":"online","updatedMs":1699999000000}`,
		"c_legacy": `{"manualState":"online","updatedMs":1699999995000}`,
		"c_bad":    `not-json`,
	}, now)
	if len(online) != 2 {
		t.Fatalf("expected 2 live sessions, got %d (%+v)", len(online), online)
	}
	if _, ok := online["sess_win"]; !ok {
		t.Fatalf("expected sess_win in online set")
	}
	if _, ok := online["sess_ohos"]; !ok {
		t.Fatalf("expected sess_ohos in online set")
	}
	if _, ok := online["sess_stale"]; ok {
		t.Fatalf("stale connection session must not be marked online")
	}
}
