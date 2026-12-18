package livekit

import (
	"context"
	"github.com/golang-jwt/jwt/v4"
	"github.com/livekit/protocol/auth"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

func TestSignalAdmissionVersionPolicy(t *testing.T) {
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	_ = rdb.Close()
	makeClient := func(versions []string) (*LiveKit, error) {
		return NewProtectedLiveKit(&config.RTC{InnerURL: "http://127.0.0.1:1", ApiKey: "test", ApiSecret: "test", SignalVersions: versions}, rdb)
	}
	for _, invalid := range [][]string{{}, {"v2"}, {"v0", "v0"}, {"v1", "/rtc"}} {
		if _, err := makeClient(invalid); err == nil {
			t.Fatal("accepted invalid signalVersions")
		}
	}
	for _, versions := range [][]string{nil, {"v0"}, {"v1"}, {"v0", "v1"}} {
		x, err := makeClient(versions)
		if err != nil {
			t.Fatal(err)
		}
		check := func(path, method string, want int) {
			r := httptest.NewRequest(method, path, nil)
			r.Header.Set("Authorization", "Bearer invalid")
			w := httptest.NewRecorder()
			x.ServeHTTP(w, r)
			if w.Code != want {
				t.Errorf("%v %s %s got %d want %d", versions, method, path, w.Code, want)
			}
		}
		for version, path := range map[string]string{"v0": "/rtc", "v1": "/rtc/v1"} {
			if len(versions) == 1 && versions[0] != version {
				check(path, "GET", 404)
				check(path+"/validate", "GET", 404)
				check(path+"/validate", "OPTIONS", 404)
				continue
			}
			check(path, "GET", 401)
			check(path+"/validate", "GET", 401)
			check(path+"/validate", "OPTIONS", 204)
			check(path, "POST", 405)
			check(path+"?publish=1", "GET", 400)
		}
		for _, path := range []string{"/rtc/v2", "/rtc/v2/validate", "/rtc/v1/extra", "/rtc/v0"} {
			check(path, "GET", 404)
		}
	}
}

type routeRedis struct {
	redis.UniversalClient
	generation string
}

func (r *routeRedis) SetNX(context.Context, string, interface{}, time.Duration) *redis.BoolCmd {
	return redis.NewBoolResult(true, nil)
}
func (r *routeRedis) Get(context.Context, string) *redis.StringCmd {
	return redis.NewStringResult(r.generation, nil)
}
func (r *routeRedis) EvalSha(context.Context, string, []string, ...interface{}) *redis.Cmd {
	return redis.NewCmdResult(1, nil)
}

func TestSignalVersionsShareAdmissionAndPreservePath(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("access_token") || r.URL.Query().Has("attributes") || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			t.Error("unsafe forwarded request")
		}
		w.Header().Set("X-Test-Path", r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	config := &config.RTC{InnerURL: backend.URL, ApiKey: "key", ApiSecret: "test-key"}
	db := &routeRedis{generation: "current"}
	x, err := NewProtectedLiveKit(config, db)
	if err != nil {
		t.Fatal(err)
	}
	claims := signalClaims{RegisteredClaims: jwt.RegisteredClaims{Subject: "alice", Issuer: config.ApiKey, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute))},
		Video: &auth.VideoGrant{RoomJoin: true, Room: "test"}, Attributes: map[string]string{admissionAttribute: "current"}}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(config.ApiSecret))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/rtc", "/rtc/v1", "/rtc/validate", "/rtc/v1/validate"} {
		for _, status := range []int{204, 403} {
			db.generation = "current"
			if status == 403 {
				db.generation = "revoked"
			}
			req := httptest.NewRequest("GET", path+"?attributes=unused", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			x.ServeHTTP(w, req)
			if w.Code != status || (status == 204 && w.Header().Get("X-Test-Path") != path) {
				t.Errorf("%s got %d want %d", path, w.Code, status)
			}
		}
	}

	// Only a still-admitted ticket can negotiate the metadata-safe v0 path.
	editable := true
	claims.Video.CanUpdateOwnMetadata = &editable
	token, err = jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(config.ApiSecret))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, generation string
		want             int
	}{
		{"/rtc/v1", "revoked", 403}, {"/rtc/v1", "current", 404},
		{"/rtc?join_request=x", "current", 403}, {"/rtc", "current", 204},
	} {
		db.generation = tc.generation
		req := httptest.NewRequest("GET", tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		x.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("metadata ticket %s %s got %d want %d", tc.path, tc.generation, w.Code, tc.want)
		}
	}
}
