package push

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
)

func TestMiPushProvider_PassThroughMinimalPayloadAndInvalidToken(t *testing.T) {
	var authHeader string
	var capturedForm url.Values
	var failInvalid atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		capturedForm, _ = url.ParseQuery(string(raw))
		w.Header().Set("Content-Type", "application/json")
		if failInvalid.Load() {
			_, _ = w.Write([]byte(`{"result":"error","code":20301,"reason":"Invalid registration id"}`))
			return
		}
		_, _ = w.Write([]byte(`{"result":"ok","code":0}`))
	}))
	defer srv.Close()

	provider, err := NewMiPushProvider(config.MiPushConfig{
		Enable:      true,
		AppSecret:   "mi_secret_abc",
		PackageName: "com.cohavora.android",
		Endpoint:    srv.URL,
		ChannelID:   "cohavora_incoming_calls",
	}, srv.Client())
	if err != nil {
		t.Fatalf("NewMiPushProvider: %v", err)
	}

	target := &model.PushDeviceToken{
		UserID:   "10004",
		DeviceID: "dev_mi",
		Platform: PlatformAndroid,
		Provider: ProviderMiPush,
		Token:    "reg_xiaomi_999",
		AppID:    "com.cohavora.android",
	}
	res := provider.Send(context.Background(), target, WakePayload{
		Type:        EventCallIncoming,
		CallID:      "call_mi_01",
		ExpiresAtMs: 1790000001000,
		TTLSeconds:  45,
	})
	if !res.Delivered || res.TokenInvalid || res.Err != nil {
		t.Fatalf("expected mipush delivered, got %+v", res)
	}
	if authHeader != "key=mi_secret_abc" {
		t.Fatalf("unexpected mipush Authorization header: %q", authHeader)
	}
	if capturedForm.Get("pass_through") != "1" ||
		capturedForm.Get("registration_id") != "reg_xiaomi_999" ||
		capturedForm.Get("restricted_package_name") != "com.cohavora.android" ||
		capturedForm.Get("time_to_live") != "45000" ||
		capturedForm.Get("extra.channel_id") != "cohavora_incoming_calls" {
		t.Fatalf("unexpected mipush form fields: %+v", capturedForm)
	}

	var decoded map[string]any
	payloadStr := capturedForm.Get("payload")
	if err := json.Unmarshal([]byte(payloadStr), &decoded); err != nil {
		t.Fatalf("unmarshal mipush payload: %v", err)
	}
	if decoded["type"] != EventCallIncoming || decoded["callID"] != "call_mi_01" {
		t.Fatalf("unexpected decoded payload: %+v", decoded)
	}
	for _, forbidden := range []string{"callerNickname", "callerUserID", "meetingTitle", "meetingID"} {
		if strings.Contains(payloadStr, forbidden) {
			t.Fatalf("mipush payload leaked forbidden field %s: %s", forbidden, payloadStr)
		}
	}

	failInvalid.Store(true)
	res2 := provider.Send(context.Background(), target, WakePayload{
		Type:   EventCallCancelled,
		CallID: "call_mi_01",
	})
	if res2.Delivered || !res2.TokenInvalid {
		t.Fatalf("expected code=20301 -> TokenInvalid=true, got %+v", res2)
	}
}
