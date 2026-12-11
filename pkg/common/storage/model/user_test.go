package model

import (
	"slices"
	"testing"
)

func TestBuildSearchTokens(t *testing.T) {
	u := &User{
		UserID:     "00000042",
		Account:    "alice.wang",
		Nickname:   "王小明",
		EmployeeNo: "EMP-1024",
		Email:      "alice@example.com",
		JobTitle:   "音视频工程师",
	}
	tokens := BuildSearchTokens(u, "研发中心", "音视频组")
	if slices.Contains(tokens, "00000042") {
		t.Fatalf("did not expect internal user_id token in %v", tokens)
	}
	for _, want := range []string{"alice.wang", "alice", "wang", "王小明", "小明", "明", "emp-1024", "1024", "研发中心", "音视频组"} {
		if !slices.Contains(tokens, want) {
			t.Fatalf("expected token %q in %v", want, tokens)
		}
	}
}

func TestLegacyUserIDTokensToStrip(t *testing.T) {
	u := &User{
		UserID:  "00000008",
		Account: "10005",
	}
	strip := LegacyUserIDTokensToStrip(u)
	if !slices.Equal(strip, []string{"00000008"}) {
		t.Fatalf("expected [00000008], got %v", strip)
	}

	same := &User{
		UserID:  "10005",
		Account: "10005",
	}
	if got := LegacyUserIDTokensToStrip(same); len(got) != 0 {
		t.Fatalf("expected no tokens stripped when Account==UserID, got %v", got)
	}
}
