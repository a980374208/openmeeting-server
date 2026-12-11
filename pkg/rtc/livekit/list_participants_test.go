package livekit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/tools/errs"
)

func TestListParticipantsDistinguishesMissingRoomFromServiceFailure(t *testing.T) {
	for _, tc := range []struct {
		code    string
		status  int
		missing bool
	}{
		{"not_found", http.StatusNotFound, true},
		{"unavailable", http.StatusServiceUnavailable, false},
	} {
		t.Run(tc.code, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": tc.code, "msg": "test response"})
			}))
			defer server.Close()
			client := newLiveKit(&config.RTC{InnerURL: server.URL, ApiKey: "test-key", ApiSecret: "test-secret"})
			_, err := client.ListParticipants(context.Background(), "expired-room")
			if err == nil || errs.ErrRecordNotFound.Is(err) != tc.missing {
				t.Fatalf("ListParticipants error = %v, want missing room = %v", err, tc.missing)
			}
		})
	}
}
