package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	apiMw "github.com/openimsdk/openmeeting-server/internal/api/mw"
	"github.com/openimsdk/openmeeting-server/pkg/callrpc"
	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/openmeeting-server/pkg/common/token"
	"github.com/openimsdk/protocol/constant"
	"google.golang.org/grpc"
)

type fakePushCallClient struct {
	callrpc.CallSignalingServiceClient
	lastRegisterReq   *callrpc.RegisterPushTokenReq
	lastUnregisterReq *callrpc.UnregisterPushTokenReq
	lastActiveReq     *callrpc.GetActiveIncomingCallReq
	activeSession     *callrpc.CallSessionDTO
}

func (f *fakePushCallClient) RegisterPushToken(_ context.Context, req *callrpc.RegisterPushTokenReq, _ ...grpc.CallOption) (*callrpc.RegisterPushTokenResp, error) {
	cp := *req
	f.lastRegisterReq = &cp
	return &callrpc.RegisterPushTokenResp{Registered: true}, nil
}

func (f *fakePushCallClient) UnregisterPushToken(_ context.Context, req *callrpc.UnregisterPushTokenReq, _ ...grpc.CallOption) (*callrpc.UnregisterPushTokenResp, error) {
	cp := *req
	f.lastUnregisterReq = &cp
	return &callrpc.UnregisterPushTokenResp{Unregistered: true}, nil
}

func (f *fakePushCallClient) GetActiveIncomingCall(_ context.Context, req *callrpc.GetActiveIncomingCallReq, _ ...grpc.CallOption) (*callrpc.GetActiveIncomingCallResp, error) {
	cp := *req
	f.lastActiveReq = &cp
	return &callrpc.GetActiveIncomingCallResp{Session: f.activeSession}, nil
}

func TestCallPushAndActiveCallRoutes_EnforceAuthAndOverwriteOpUserID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tok := token.New(1, "secret-push-api")
	t1, _, err := tok.CreateAccessToken(token.AccessClaims{UserID: "u-001", SessionID: "s"}, tok.Expires)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	userFake := &fakeUserClient{storedToken: t1}
	mwApi := apiMw.NewWithSession(userFake, tok, nil, config.TokenConfig{})

	callClient := &fakePushCallClient{
		activeSession: &callrpc.CallSessionDTO{
			CallID:       "call_api_1",
			CallerUserID: "u-002",
			CalleeUserID: "u-001",
			State:        callrpc.CallStateRinging,
		},
	}
	callApi := NewCallApi(callClient)

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(constant.OperationID, "op-test-1")
		c.Next()
	})
	userGroup := r.Group("/user", mwApi.CheckToken)
	userGroup.POST("/register_push_token", callApi.RegisterPushToken)
	userGroup.POST("/unregister_push_token", callApi.UnregisterPushToken)
	callGroup := r.Group("/call", mwApi.CheckToken)
	callGroup.POST("/active", callApi.GetActiveIncomingCall)

	// 1. Unauthenticated request without token must fail CheckToken (errCode != 0).
	wUnauth := httptest.NewRecorder()
	reqUnauth := httptest.NewRequest(http.MethodPost, "/call/active", bytes.NewReader([]byte(`{}`)))
	reqUnauth.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wUnauth, reqUnauth)
	var unauthEnv struct {
		ErrCode int `json:"errCode"`
	}
	_ = json.Unmarshal(wUnauth.Body.Bytes(), &unauthEnv)
	if unauthEnv.ErrCode == 0 {
		t.Fatalf("expected unauthenticated /call/active rejected, body=%s", wUnauth.Body.String())
	}
	if callClient.lastActiveReq != nil {
		t.Fatalf("expected RPC not called when CheckToken rejects")
	}

	// 2. Spoofed userID in /user/register_push_token body must be overwritten by opUserID(c).
	regBody := []byte(`{"userID":"u-attacker","deviceID":"dev1","platform":"android","provider":"mipush","token":"reg123","appID":"com.cohavora.android"}`)
	reqReg := httptest.NewRequest(http.MethodPost, "/user/register_push_token", bytes.NewReader(regBody))
	reqReg.Header.Set("Content-Type", "application/json")
	reqReg.Header.Set("token", t1)
	wReg := httptest.NewRecorder()
	r.ServeHTTP(wReg, reqReg)
	var regEnv struct {
		ErrCode int `json:"errCode"`
	}
	_ = json.Unmarshal(wReg.Body.Bytes(), &regEnv)
	if wReg.Code != http.StatusOK || regEnv.ErrCode != 0 {
		t.Fatalf("register failed: status=%d body=%s", wReg.Code, wReg.Body.String())
	}
	if callClient.lastRegisterReq == nil || callClient.lastRegisterReq.UserID != "u-001" {
		t.Fatalf("expected opUserID u-001 bound on RegisterPushToken, got %+v", callClient.lastRegisterReq)
	}

	// 3. POST /call/active binds opUserID(c) even with empty body and returns ringing session.
	reqActive := httptest.NewRequest(http.MethodPost, "/call/active", bytes.NewReader([]byte(`{"userID":"u-attacker"}`)))
	reqActive.Header.Set("Content-Type", "application/json")
	reqActive.Header.Set("token", t1)
	wActive := httptest.NewRecorder()
	r.ServeHTTP(wActive, reqActive)
	var activeEnv struct {
		ErrCode int `json:"errCode"`
		Data    struct {
			Session *callrpc.CallSessionDTO `json:"session"`
		} `json:"data"`
	}
	if err := json.Unmarshal(wActive.Body.Bytes(), &activeEnv); err != nil || activeEnv.ErrCode != 0 ||
		activeEnv.Data.Session == nil || activeEnv.Data.Session.CallID != "call_api_1" {
		t.Fatalf("unexpected /call/active response: status=%d body=%s", wActive.Code, wActive.Body.String())
	}
	if callClient.lastActiveReq == nil || callClient.lastActiveReq.UserID != "u-001" {
		t.Fatalf("expected opUserID u-001 bound on GetActiveIncomingCall, got %+v", callClient.lastActiveReq)
	}

	// 4. POST /user/unregister_push_token binds opUserID(c).
	unregBody := []byte(`{"userID":"u-attacker","deviceID":"dev1","provider":"mipush"}`)
	reqUnreg := httptest.NewRequest(http.MethodPost, "/user/unregister_push_token", bytes.NewReader(unregBody))
	reqUnreg.Header.Set("Content-Type", "application/json")
	reqUnreg.Header.Set("token", t1)
	wUnreg := httptest.NewRecorder()
	r.ServeHTTP(wUnreg, reqUnreg)
	if wUnreg.Code != http.StatusOK || callClient.lastUnregisterReq == nil || callClient.lastUnregisterReq.UserID != "u-001" {
		t.Fatalf("unexpected unregister result: status=%d req=%+v body=%s", wUnreg.Code, callClient.lastUnregisterReq, wUnreg.Body.String())
	}

}
