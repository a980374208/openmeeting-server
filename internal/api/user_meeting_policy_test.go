package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/openimsdk/openmeeting-server/pkg/callrpc"
	"github.com/openimsdk/openmeeting-server/pkg/rpcclient"
	"github.com/openimsdk/openmeeting-server/pkg/sessionrpc"
	"github.com/openimsdk/protocol/constant"
	pbmeeting "github.com/openimsdk/protocol/openmeeting/meeting"
	pbuser "github.com/openimsdk/protocol/openmeeting/user"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

type fakePasswordUserClient struct {
	pbuser.UserClient
	sawVerify  bool
	sawCurrent string
	lastReq    *pbuser.UpdateUserPasswordReq
}

func (f *fakePasswordUserClient) UpdateUserPassword(ctx context.Context, req *pbuser.UpdateUserPasswordReq, _ ...grpc.CallOption) (*pbuser.UpdateUserPasswordResp, error) {
	if vals, ok := ctx.Value("cohavora-verify-current-password").([]string); ok && len(vals) > 0 && vals[0] == "true" {
		f.sawVerify = true
	}
	if vals, ok := ctx.Value("cohavora-current-password-bin").([]string); ok && len(vals) > 0 {
		f.sawCurrent = vals[0]
	}
	cp := *req
	f.lastReq = &cp
	return &pbuser.UpdateUserPasswordResp{}, nil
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

func TestUserApi_UpdateUserPassword_ForwardsCurrentPasswordContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fc := &fakePasswordUserClient{}
	u := NewUserApi(fc)
	r := gin.New()
	r.POST("/user/update_user_password", func(c *gin.Context) {
		c.Set(constant.OpUserID, "u_100")
		c.Next()
	}, u.UpdateUserPassword)

	payload := []byte(`{"currentPassword":"旧密码123","password":"new1234"}`)
	req := httptest.NewRequest(http.MethodPost, "/user/update_user_password", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK || !fc.sawVerify || fc.sawCurrent != "旧密码123" || fc.lastReq == nil || fc.lastReq.UserID != "u_100" {
		t.Fatalf("unexpected UpdateUserPassword forwarding: status=%d verify=%v curr=%q req=%+v body=%s",
			w.Code, fc.sawVerify, fc.sawCurrent, fc.lastReq, w.Body.String())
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
