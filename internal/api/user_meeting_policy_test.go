package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/openimsdk/openmeeting-server/pkg/callrpc"
	"github.com/openimsdk/openmeeting-server/pkg/rpcclient"
	"github.com/openimsdk/openmeeting-server/pkg/sessionrpc"
	"github.com/openimsdk/protocol/constant"
	pbmeeting "github.com/openimsdk/protocol/openmeeting/meeting"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

type endMeetingRecorder struct {
	pbmeeting.MeetingServiceClient
	request *pbmeeting.EndMeetingReq
}

func (r *endMeetingRecorder) EndMeeting(_ context.Context, req *pbmeeting.EndMeetingReq, _ ...grpc.CallOption) (*pbmeeting.EndMeetingResp, error) {
	r.request = req
	return &pbmeeting.EndMeetingResp{}, nil
}

func TestEndMeetingJSONPresence(t *testing.T) {
	client := &endMeetingRecorder{}
	router := gin.New()
	api := NewMeetingApi(rpcclient.Meeting{Client: client})
	router.POST("/meeting/end_meeting", api.EndMeeting)
	for _, tc := range []struct {
		body string
		want *pbmeeting.MeetingEndType
	}{
		{`{"meetingID":"m"}`, nil},
		{`{"meetingID":"m","endType":null}`, nil},
		{`{"meetingID":"m","endType":99}`, nil},
		{`{"meetingID":"m","endType":0}`, pbmeeting.MeetingEndType_CancelType.Enum()},
		{`{"meetingID":"m","endType":1}`, pbmeeting.MeetingEndType_EndType.Enum()},
	} {
		client.request = nil
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/meeting/end_meeting", strings.NewReader(tc.body)))
		var result struct {
			ErrCode int `json:"errCode"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || (result.ErrCode == 0) != (tc.want != nil) {
			t.Fatalf("unexpected response for %s: code=%d err=%v", tc.body, result.ErrCode, err)
		}
		if (client.request == nil) != (tc.want == nil) || (tc.want != nil && (client.request.EndType == nil || *client.request.EndType != *tc.want)) {
			t.Fatalf("unexpected RPC for %s", tc.body)
		}
	}
}

type fakePolicyMeetingClient struct {
	pbmeeting.MeetingServiceClient
}

func (f *fakePolicyMeetingClient) BookMeeting(_ context.Context, req *pbmeeting.BookMeetingReq, opts ...grpc.CallOption) (*pbmeeting.BookMeetingResp, error) {
	return &pbmeeting.BookMeetingResp{E2EeRequired: req.E2EeRequired,
		Detail: &pbmeeting.MeetingInfoSetting{E2EeRequired: req.E2EeRequired,
			Info: &pbmeeting.MeetingInfo{
				SystemGenerated:       &pbmeeting.SystemGeneratedMeetingInfo{MeetingID: "m_book_1", CreatorUserID: req.CreatorUserID},
				CreatorDefinedMeeting: req.CreatorDefinedMeetingInfo,
			},
		},
	}, nil
}

func (f *fakePolicyMeetingClient) GetMeeting(_ context.Context, req *pbmeeting.GetMeetingReq, opts ...grpc.CallOption) (*pbmeeting.GetMeetingResp, error) {
	return &pbmeeting.GetMeetingResp{
		MeetingDetail: &pbmeeting.MeetingInfoSetting{E2EeRequired: proto.Bool(true),
			Info: &pbmeeting.MeetingInfo{
				SystemGenerated:       &pbmeeting.SystemGeneratedMeetingInfo{MeetingID: req.MeetingID, CreatorUserID: "u_1"},
				CreatorDefinedMeeting: &pbmeeting.CreatorDefinedMeetingInfo{Title: "Single Detail"},
			},
		},
	}, nil
}

func (f *fakePolicyMeetingClient) GetMeetings(_ context.Context, _ *pbmeeting.GetMeetingsReq, opts ...grpc.CallOption) (*pbmeeting.GetMeetingsResp, error) {
	return &pbmeeting.GetMeetingsResp{
		MeetingDetails: []*pbmeeting.MeetingInfoSetting{
			{
				E2EeRequired: proto.Bool(true),
				Info: &pbmeeting.MeetingInfo{
					SystemGenerated:       &pbmeeting.SystemGeneratedMeetingInfo{MeetingID: "m_e2ee_on", CreatorUserID: "u_1"},
					CreatorDefinedMeeting: &pbmeeting.CreatorDefinedMeetingInfo{Title: "E2EE On"},
				},
			},
			{
				E2EeRequired: proto.Bool(false),
				Info: &pbmeeting.MeetingInfo{
					SystemGenerated:       &pbmeeting.SystemGeneratedMeetingInfo{MeetingID: "m_e2ee_off", CreatorUserID: "u_1"},
					CreatorDefinedMeeting: &pbmeeting.CreatorDefinedMeetingInfo{Title: "E2EE Off"},
				},
			},
			{}, // historical room with an unknown policy
		},
	}, nil
}

func TestMissingSessionService(t *testing.T) {
	api := NewUserApiWithSession(nil, nil, nil)
	for _, handle := range []gin.HandlerFunc{api.UserLogin, api.UserLogout, api.ListUserSessions, api.UpdateUserPassword} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader("{}"))
		handle(c)
		var resp struct{ ErrCode int }
		if json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.ErrCode == 0 {
			t.Fatal("missing session service accepted")
		}
	}
}

type policyInviteesClient struct {
	callrpc.CallSignalingServiceClient
}

func (policyInviteesClient) SetMeetingInvitees(_ context.Context, req *callrpc.SetMeetingInviteesReq, _ ...grpc.CallOption) (*callrpc.SetMeetingInviteesResp, error) {
	return &callrpc.SetMeetingInviteesResp{InviteeUserIDs: req.InviteeUserIDs}, nil
}
func (policyInviteesClient) GetMeetingInviteesBatch(_ context.Context, req *callrpc.GetMeetingInviteesBatchReq, _ ...grpc.CallOption) (*callrpc.GetMeetingInviteesBatchResp, error) {
	users := map[string][]string{}
	for _, id := range req.MeetingIDs {
		users[id] = []string{"guest"}
	}
	return &callrpc.GetMeetingInviteesBatchResp{Invitees: users}, nil
}
func TestMeetingApi_E2EEProjection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client callrpc.CallSignalingServiceClient
	}{
		{"no_invitee_service", nil}, {"with_invitees", policyInviteesClient{}},
	} {
		t.Run(tc.name, func(t *testing.T) { checkPolicyProjection(t, tc.client) })
	}
}
func checkPolicyProjection(t *testing.T, invites callrpc.CallSignalingServiceClient) {
	gin.SetMode(gin.TestMode)
	m := NewMeetingApi(rpcclient.Meeting{Client: &fakePolicyMeetingClient{}, CallClient: invites})
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(constant.OpUserID, "u_1")
		c.Next()
	})
	r.POST("/meeting/book_meeting", m.BookMeeting)
	r.POST("/meeting/get_meeting", m.GetMeeting)
	r.POST("/meeting/get_meetings", m.GetMeetings)

	// 1. BookMeeting injects e2eeRequired on both top-level and detail
	bookBody := []byte(`{"inviteeUserIDs":["guest"],"creatorDefinedMeetingInfo":{"title":"Encrypted","scheduledTime":1700000000,"meetingDuration":3600}}`)
	bookReq := httptest.NewRequest(http.MethodPost, "/meeting/book_meeting", bytes.NewReader(bookBody))
	bookReq.Header.Set("X-Meeting-E2EE-Required", "true")
	wBook := httptest.NewRecorder()
	r.ServeHTTP(wBook, bookReq)
	var bookEnv struct {
		ErrCode int            `json:"errCode"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(wBook.Body.Bytes(), &bookEnv); err != nil {
		t.Fatalf("unmarshal BookMeeting: %v", err)
	}
	bookDetail, _ := bookEnv.Data["detail"].(map[string]any)
	if bookEnv.ErrCode != 0 || bookEnv.Data["e2eeRequired"] != true || bookDetail["e2eeRequired"] != true {
		t.Fatalf("expected BookMeeting e2eeRequired projected, got %+v", bookEnv.Data)
	}

	// 2. GetMeeting injects e2eeRequired on meetingDetail
	wGet := httptest.NewRecorder()
	r.ServeHTTP(wGet, httptest.NewRequest(http.MethodPost, "/meeting/get_meeting", bytes.NewReader([]byte(`{"meetingID":"m_book_1"}`))))
	var getEnv struct {
		ErrCode int `json:"errCode"`
		Data    struct {
			MeetingDetail map[string]any `json:"meetingDetail"`
		} `json:"data"`
	}
	if err := json.Unmarshal(wGet.Body.Bytes(), &getEnv); err != nil {
		t.Fatalf("unmarshal GetMeeting: %v", err)
	}
	if getEnv.ErrCode != 0 || getEnv.Data.MeetingDetail["e2eeRequired"] != true {
		t.Fatalf("expected GetMeeting e2eeRequired=true, got %+v", getEnv.Data.MeetingDetail)
	}

	// 3. GetMeetings injects per-meeting e2eeRequired booleans
	wList := httptest.NewRecorder()
	r.ServeHTTP(wList, httptest.NewRequest(http.MethodPost, "/meeting/get_meetings", bytes.NewReader([]byte(`{"status":["scheduled"]}`))))
	var listEnv struct {
		ErrCode int `json:"errCode"`
		Data    struct {
			MeetingDetails []map[string]any `json:"meetingDetails"`
		} `json:"data"`
	}
	if err := json.Unmarshal(wList.Body.Bytes(), &listEnv); err != nil {
		t.Fatalf("unmarshal GetMeetings: %v", err)
	}
	if listEnv.ErrCode != 0 || len(listEnv.Data.MeetingDetails) != 3 ||
		listEnv.Data.MeetingDetails[0]["e2eeRequired"] != true ||
		listEnv.Data.MeetingDetails[1]["e2eeRequired"] != false {
		t.Fatalf("expected GetMeetings e2eeRequired [true, false], got %+v", listEnv.Data.MeetingDetails)
	}
	if _, ok := listEnv.Data.MeetingDetails[2]["e2eeRequired"]; ok {
		t.Fatal("unknown policy must be omitted")
	}

	for _, detail := range []map[string]any{bookDetail, getEnv.Data.MeetingDetail, listEnv.Data.MeetingDetails[0], listEnv.Data.MeetingDetails[1]} {
		users, present := detail["inviteeUserIDs"]
		if invites == nil {
			if present {
				t.Fatal("unexpected invitees")
			}
			continue
		}
		list, ok := users.([]any)
		if !ok || len(list) != 1 || list[0] != "guest" {
			t.Fatalf("wrong invitees: %v", users)
		}
	}

}

type passwordBodyClient struct {
	sessionrpc.SessionAuthServiceClient
	received sessionrpc.ChangePasswordReq
}

func (f *passwordBodyClient) ChangePassword(ctx context.Context, req *sessionrpc.ChangePasswordReq, _ ...grpc.CallOption) (*sessionrpc.ChangePasswordResp, error) {
	f.received = *req
	return &sessionrpc.ChangePasswordResp{}, nil
}
func TestChangePasswordUsesSessionRPCBody(t *testing.T) {
	f := &passwordBodyClient{}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{"currentPassword":"旧口令123","password":"newpass123"}`))
	c.Set(constant.OpUserID, "u1")
	NewUserApiWithSession(nil, f, nil).UpdateUserPassword(c)
	if f.received.UserID != "u1" || f.received.CurrentPassword != "旧口令123" || f.received.Password != "newpass123" {
		t.Fatal("incomplete password change request")
	}
}

type updateWireRecorder struct {
	pbmeeting.MeetingServiceClient
	request *pbmeeting.UpdateMeetingRequest
}

func (r *updateWireRecorder) UpdateMeeting(_ context.Context, req *pbmeeting.UpdateMeetingRequest, _ ...grpc.CallOption) (*pbmeeting.UpdateMeetingResp, error) {
	r.request = req
	return &pbmeeting.UpdateMeetingResp{}, nil
}

func TestMeetingUpdateWrapperInteroperability(t *testing.T) {
	client := &updateWireRecorder{}
	api := NewMeetingApi(rpcclient.Meeting{Client: client})
	router := gin.New()
	router.POST("/meeting/update_meeting", api.UpdateMeeting)
	for _, body := range []string{
		`{"meetingID":"m","title":"test","lockMeeting":false,"meetingDuration":60,"future":1}`,
		`{"meetingID":"m","title":{"value":"test"},"lockMeeting":{"value":false},"meetingDuration":{"value":"60"}}`,
	} {
		client.request = nil
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/meeting/update_meeting", strings.NewReader(body)))
		req := client.request
		if req == nil || req.MeetingID != "m" || req.Title.GetValue() != "test" || req.LockMeeting == nil ||
			req.LockMeeting.GetValue() || req.MeetingDuration.GetValue() != 60 {
			t.Fatal("lost explicit false or changed meeting fields")
		}
	}
	// The previous reader knows only the canonical field, even during a dual-key transition.
	payload, err := json.Marshal(&pbmeeting.GetMeetingResp{MeetingDetail: &pbmeeting.MeetingInfoSetting{}})
	var old struct {
		Detail *json.RawMessage `json:"meetingDetail"`
	}
	if err != nil || json.Unmarshal(payload, &old) != nil || old.Detail == nil {
		t.Fatal("current meeting response no longer readable by canonical old reader")
	}
}
