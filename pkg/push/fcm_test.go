package push

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
)

func generateTestServiceAccountJSON(t *testing.T, tokenURI string) string {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("MarshalPKCS8PrivateKey: %v", err)
	}
	pemBlock := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	sa := map[string]string{
		"type":         "service_account",
		"project_id":   "cohavora-test-proj",
		"client_email": "push@cohavora-test-proj.iam.gserviceaccount.com",
		"private_key":  string(pemBlock),
		"token_uri":    tokenURI,
	}
	raw, err := json.Marshal(sa)
	if err != nil {
		t.Fatalf("Marshal SA: %v", err)
	}
	return string(raw)
}

func TestFCMProvider_TokenExchangeCachingMinimalPayloadAndUnregistered(t *testing.T) {
	var oauthCalls atomic.Int32
	var sendAuthHeader string
	var capturedBody map[string]any
	var nextStatus atomic.Int32
	nextStatus.Store(http.StatusOK)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/v4/token":
			oauthCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"tok_abc_123","expires_in":3600,"token_type":"Bearer"}`))
		case "/v1/projects/cohavora-test-proj/messages:send":
			sendAuthHeader = r.Header.Get("Authorization")
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &capturedBody)
			code := int(nextStatus.Load())
			w.WriteHeader(code)
			if code == http.StatusNotFound {
				_, _ = w.Write([]byte(`{"error":{"code":404,"message":"Requested entity was not found.","status":"NOT_FOUND","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"name":"projects/cohavora-test-proj/messages/1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	provider, err := NewFCMProvider(config.FCMConfig{
		Enable:             true,
		ServiceAccountJSON: generateTestServiceAccountJSON(t, srv.URL+"/oauth2/v4/token"),
		EndpointBase:       srv.URL,
	}, srv.Client())
	if err != nil {
		t.Fatalf("NewFCMProvider: %v", err)
	}

	target := &model.PushDeviceToken{
		UserID:   "10004",
		DeviceID: "dev_1",
		Platform: PlatformAndroid,
		Provider: ProviderFCM,
		Token:    "fcm_reg_token_xyz",
	}
	msg := WakePayload{
		Type:        EventCallIncoming,
		CallID:      "call_123456",
		ExpiresAtMs: 1790000000000,
		TTLSeconds:  45,
	}

	res := provider.Send(context.Background(), target, msg)
	if !res.Delivered || res.TokenInvalid || res.Err != nil {
		t.Fatalf("expected delivered success, got %+v", res)
	}
	if sendAuthHeader != "Bearer tok_abc_123" {
		t.Fatalf("unexpected authorization header: %q", sendAuthHeader)
	}

	msgMap := capturedBody["message"].(map[string]any)
	androidMap := msgMap["android"].(map[string]any)
	if androidMap["priority"] != "HIGH" || androidMap["ttl"] != "45s" {
		t.Fatalf("unexpected android config: %+v", androidMap)
	}
	dataMap := msgMap["data"].(map[string]any)
	if len(dataMap) != 3 || dataMap["type"] != EventCallIncoming || dataMap["callID"] != "call_123456" {
		t.Fatalf("unexpected data payload (must contain only type, callID, expiresAtMs): %+v", dataMap)
	}
	if _, hasNotif := msgMap["notification"]; hasNotif {
		t.Fatalf("FCM message must be data-only, got notification key")
	}
	for _, forbidden := range []string{"callerNickname", "callerUserID", "meetingTitle", "meetingID"} {
		if _, exists := dataMap[forbidden]; exists {
			t.Fatalf("minimal wake payload must not leak %s", forbidden)
		}
	}

	// Second send should reuse cached OAuth access token without hitting /oauth2/v4/token again.
	nextStatus.Store(http.StatusNotFound)
	res2 := provider.Send(context.Background(), target, msg)
	if res2.Delivered || !res2.TokenInvalid {
		t.Fatalf("expected UNREGISTERED tokenInvalid=true, got %+v", res2)
	}
	if oauthCalls.Load() != 1 {
		t.Fatalf("expected OAuth2 token cached (1 call), got %d", oauthCalls.Load())
	}
}

func TestFCMProvider_SingleflightOAuthAndUnauthorizedRetry(t *testing.T) {
	var oauthSeq atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/v4/token":
			time.Sleep(15 * time.Millisecond)
			n := oauthSeq.Add(1)
			tok := "tok_initial"
			if n > 1 {
				tok = "tok_refreshed"
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"` + tok + `","expires_in":3600,"token_type":"Bearer"}`))
		case "/v1/projects/cohavora-test-proj/messages:send":
			if r.Header.Get("Authorization") == "Bearer tok_initial" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":401,"status":"UNAUTHENTICATED"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"name":"projects/cohavora-test-proj/messages/retry-ok"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	provider, err := NewFCMProvider(config.FCMConfig{
		Enable:             true,
		ServiceAccountJSON: generateTestServiceAccountJSON(t, srv.URL+"/oauth2/v4/token"),
		EndpointBase:       srv.URL,
	}, srv.Client())
	if err != nil {
		t.Fatalf("NewFCMProvider: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, gErr := provider.getAccessToken(context.Background()); gErr != nil {
				t.Errorf("concurrent getAccessToken failed: %v", gErr)
			}
		}()
	}
	wg.Wait()
	if got := oauthSeq.Load(); got != 1 {
		t.Fatalf("expected 1 singleflight OAuth call under concurrency, got %d", got)
	}

	res := provider.Send(context.Background(), &model.PushDeviceToken{
		UserID:   "10004",
		DeviceID: "dev_1",
		Platform: PlatformAndroid,
		Provider: ProviderFCM,
		Token:    "fcm_reg_token_retry",
	}, WakePayload{Type: EventCallIncoming, CallID: "call_retry"})
	if !res.Delivered || res.Err != nil {
		t.Fatalf("expected 401 retry to refresh token and succeed, got %+v", res)
	}
	if got := oauthSeq.Load(); got != 2 {
		t.Fatalf("expected 2nd OAuth token exchange after 401, got %d", got)
	}
}
