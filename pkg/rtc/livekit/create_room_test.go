package livekit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/livekit/protocol/livekit"
	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/proto"
)

func TestCreateRoomReportsSIDOnCreatorTicketFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.HasSuffix(req.URL.Path, "/CreateRoom") {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/protobuf")
		payload, _ := proto.Marshal(&livekit.Room{Sid: "RM_partial"})
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	_ = rdb.Close()
	client, err := NewProtectedLiveKit(&config.RTC{InnerURL: server.URL, ApiKey: "test-key", ApiSecret: "test-secret"}, rdb)
	if err != nil {
		t.Fatal(err)
	}
	sid, token, endpoint, err := client.CreateRoom(context.Background(), "partial", "creator", nil, nil)
	if err == nil || sid != "RM_partial" || token != "" || endpoint != "" {
		t.Fatalf("expected created SID and failed token issuance, got sid=%q, err=%v", sid, err)
	}
}
