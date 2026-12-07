package push

import (
	"context"
	"strings"

	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
)

const (
	PlatformAndroid = "android"
	PlatformIOS     = "ios"
	PlatformOHOS    = "ohos"

	ProviderMiPush   = "mipush"
	ProviderFCM      = "fcm"
	ProviderHMS      = "hms"
	ProviderOPPO     = "oppo"
	ProviderVivo     = "vivo"
	ProviderHonor    = "honor"
	ProviderAPNsVoIP = "apns_voip"
	ProviderOHOSPush = "ohos_push"
	ProviderWebhook  = "webhook"

	EventCallIncoming  = "call.incoming"
	EventCallCancelled = "call.cancelled"
	EventCallTimeout   = "call.timeout"
	EventCallEnded     = "call.ended"
)

func IsValidPlatform(platform string) bool {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case PlatformAndroid, PlatformIOS, PlatformOHOS:
		return true
	default:
		return false
	}
}

func IsValidProvider(provider string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case ProviderMiPush,
		ProviderFCM,
		ProviderHMS,
		ProviderOPPO,
		ProviderVivo,
		ProviderHonor,
		ProviderAPNsVoIP,
		ProviderOHOSPush,
		ProviderWebhook:
		return true
	default:
		return false
	}
}

// WakePayload strictly carries minimal wake metadata only.
// Never add caller nicknames, user IDs, meeting IDs, or titles here.
type WakePayload struct {
	Type        string `json:"type"`
	CallID      string `json:"callID"`
	ExpiresAtMs int64  `json:"expiresAtMs,omitempty"`
	TTLSeconds  int    `json:"-"`
}

type SendResult struct {
	Delivered    bool
	TokenInvalid bool
	ProviderCode string
	Err          error
}

type Provider interface {
	Name() string
	Send(ctx context.Context, target *model.PushDeviceToken, msg WakePayload) SendResult
}
