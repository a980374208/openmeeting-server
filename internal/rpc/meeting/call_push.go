package meeting

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/callrpc"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/database"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/push"
	"github.com/openimsdk/tools/errs"
	"github.com/openimsdk/tools/log"
)

// In-memory fallback store used strictly in unit tests when pushTokenStore == nil.
type memPushTokenStore struct {
	mu      sync.Mutex
	records map[string]*model.PushDeviceToken // key: deviceID + "|" + provider
}

var testMemPushTokens = &memPushTokenStore{
	records: make(map[string]*model.PushDeviceToken),
}

func newMemPushTokenStore() *memPushTokenStore {
	return &memPushTokenStore{
		records: make(map[string]*model.PushDeviceToken),
	}
}

func (m *memPushTokenStore) Upsert(_ context.Context, rec *model.PushDeviceToken) error {
	if rec == nil || rec.UserID == "" || rec.DeviceID == "" || rec.Provider == "" || rec.Token == "" {
		return errs.ErrArgs.WrapMsg("invalid push token record")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, existing := range m.records {
		if existing.Provider == rec.Provider && existing.Token == rec.Token &&
			(existing.DeviceID != rec.DeviceID || existing.UserID != rec.UserID) {
			delete(m.records, key)
		}
	}
	cp := *rec
	if cp.UpdatedAtMs <= 0 {
		cp.UpdatedAtMs = time.Now().UnixMilli()
	}
	m.records[cp.DeviceID+"|"+cp.Provider] = &cp
	return nil
}

func (m *memPushTokenStore) Delete(_ context.Context, userID, deviceID, provider string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, existing := range m.records {
		if existing.UserID != userID {
			continue
		}
		if deviceID != "" && existing.DeviceID != deviceID {
			continue
		}
		if provider != "" && existing.Provider != provider {
			continue
		}
		delete(m.records, key)
	}
	return nil
}

func (m *memPushTokenStore) DeleteByUserID(_ context.Context, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, existing := range m.records {
		if existing.UserID == userID {
			delete(m.records, key)
		}
	}
	return nil
}

func (m *memPushTokenStore) DeleteByProviderToken(_ context.Context, provider, token string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, existing := range m.records {
		if existing.Provider == provider && existing.Token == token {
			delete(m.records, key)
		}
	}
	return nil
}

func (m *memPushTokenStore) FindByUserID(_ context.Context, userID string) ([]*model.PushDeviceToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*model.PushDeviceToken
	for _, existing := range m.records {
		if existing.UserID == userID {
			cp := *existing
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (s *meetingServer) effectivePushTokenStore() database.PushTokenStore {
	if s.pushTokenStore != nil {
		return s.pushTokenStore
	}
	return testMemPushTokens
}

func (s *meetingServer) dispatchCallWakeAsync(userID string, msg push.WakePayload) {
	if s.pushDispatcher == nil || !s.pushDispatcher.Enabled() || userID == "" || msg.CallID == "" {
		return
	}
	dispatcher := s.pushDispatcher
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		dispatcher.DispatchCallWake(ctx, userID, msg)
	}()
}

func (s *meetingServer) clearUserPushTokens(ctx context.Context, userID string) {
	if userID == "" {
		return
	}
	if err := s.effectivePushTokenStore().DeleteByUserID(ctx, userID); err != nil {
		log.ZWarn(ctx, "clear user push tokens failed", err, "userID", userID)
	}
}

func (s *meetingServer) clearUserDevicePushTokens(ctx context.Context, userID string, deviceIDs []string) {
	if userID == "" {
		return
	}
	if len(deviceIDs) == 0 {
		s.clearUserPushTokens(ctx, userID)
		return
	}
	store := s.effectivePushTokenStore()
	for _, did := range deviceIDs {
		did = strings.TrimSpace(did)
		if did == "" {
			continue
		}
		if err := store.Delete(ctx, userID, did, ""); err != nil {
			log.ZWarn(ctx, "clear user device push token failed", err, "userID", userID, "deviceID", did)
		}
	}
}

func (s *meetingServer) RegisterPushToken(ctx context.Context, req *callrpc.RegisterPushTokenReq) (*callrpc.RegisterPushTokenResp, error) {
	userID, err := resolveAuthenticatedUserID(ctx, req.UserID)
	if err != nil {
		return nil, err
	}
	deviceID := strings.TrimSpace(req.DeviceID)
	platform := strings.ToLower(strings.TrimSpace(req.Platform))
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	token := strings.TrimSpace(req.Token)
	appID := strings.TrimSpace(req.AppID)

	if userID == "" {
		return nil, errs.ErrArgs.WrapMsg("userID is required")
	}
	if len(deviceID) == 0 || len(deviceID) > 128 {
		return nil, errs.ErrArgs.WrapMsg("deviceID must be 1..128 chars")
	}
	if !push.IsValidPlatform(platform) {
		return nil, errs.ErrArgs.WrapMsg("unsupported push platform: " + req.Platform)
	}
	if !push.IsValidProvider(provider) {
		return nil, errs.ErrArgs.WrapMsg("unsupported push provider: " + req.Provider)
	}
	if len(token) == 0 || len(token) > 4096 {
		return nil, errs.ErrArgs.WrapMsg("token must be 1..4096 chars")
	}

	rec := &model.PushDeviceToken{
		UserID:      userID,
		DeviceID:    deviceID,
		Platform:    platform,
		Provider:    provider,
		Token:       token,
		AppID:       appID,
		Sandbox:     req.Sandbox,
		UpdatedAtMs: time.Now().UnixMilli(),
	}
	if err := s.effectivePushTokenStore().Upsert(ctx, rec); err != nil {
		return nil, err
	}
	return &callrpc.RegisterPushTokenResp{Registered: true}, nil
}

func (s *meetingServer) UnregisterPushToken(ctx context.Context, req *callrpc.UnregisterPushTokenReq) (*callrpc.UnregisterPushTokenResp, error) {
	userID, err := resolveAuthenticatedUserID(ctx, req.UserID)
	if err != nil {
		return nil, err
	}
	if userID == "" {
		return nil, errs.ErrArgs.WrapMsg("userID is required")
	}
	deviceID := strings.TrimSpace(req.DeviceID)
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	if provider != "" && !push.IsValidProvider(provider) {
		return nil, errs.ErrArgs.WrapMsg("unsupported push provider: " + req.Provider)
	}

	store := s.effectivePushTokenStore()
	if deviceID == "" && provider == "" {
		if err := store.DeleteByUserID(ctx, userID); err != nil {
			return nil, err
		}
	} else {
		if err := store.Delete(ctx, userID, deviceID, provider); err != nil {
			return nil, err
		}
	}
	return &callrpc.UnregisterPushTokenResp{Unregistered: true}, nil
}
