package push

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
)

type memTestStore struct {
	mu      sync.Mutex
	records []*model.PushDeviceToken
	pruned  []string
}

func (s *memTestStore) Upsert(_ context.Context, rec *model.PushDeviceToken) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, rec)
	return nil
}
func (s *memTestStore) Delete(_ context.Context, _, _, _ string) error { return nil }
func (s *memTestStore) DeleteByUserID(_ context.Context, _ string) error {
	return nil
}
func (s *memTestStore) DeleteByProviderToken(_ context.Context, provider, token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruned = append(s.pruned, provider+":"+token)
	kept := s.records[:0]
	for _, r := range s.records {
		if r.Provider == provider && r.Token == token {
			continue
		}
		kept = append(kept, r)
	}
	s.records = kept
	return nil
}
func (s *memTestStore) FindByUserID(_ context.Context, userID string) ([]*model.PushDeviceToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*model.PushDeviceToken
	for _, r := range s.records {
		if r.UserID == userID {
			out = append(out, r)
		}
	}
	return out, nil
}

type fakeProvider struct {
	name string
	fn   func(target *model.PushDeviceToken, msg WakePayload) SendResult
}

func (f *fakeProvider) Name() string { return f.name }
func (f *fakeProvider) Send(_ context.Context, target *model.PushDeviceToken, msg WakePayload) SendResult {
	return f.fn(target, msg)
}

func TestDispatcher_FanOutSkipsUnconfiguredAndPrunesInvalidTokens(t *testing.T) {
	store := &memTestStore{
		records: []*model.PushDeviceToken{
			{UserID: "u_bob", DeviceID: "d1", Platform: PlatformAndroid, Provider: ProviderMiPush, Token: "tok_mi_ok"},
			{UserID: "u_bob", DeviceID: "d2", Platform: PlatformAndroid, Provider: ProviderFCM, Token: "tok_fcm_dead"},
			{UserID: "u_bob", DeviceID: "d3", Platform: PlatformIOS, Provider: ProviderAPNsVoIP, Token: "tok_apns_reserved"},
		},
	}

	var mu sync.Mutex
	sentTo := make([]string, 0, 2)
	d := NewDispatcherWithProviders(
		store,
		2*time.Second,
		&fakeProvider{
			name: ProviderMiPush,
			fn: func(target *model.PushDeviceToken, msg WakePayload) SendResult {
				mu.Lock()
				sentTo = append(sentTo, target.Provider+":"+msg.CallID)
				mu.Unlock()
				return SendResult{Delivered: true}
			},
		},
		&fakeProvider{
			name: ProviderFCM,
			fn: func(target *model.PushDeviceToken, msg WakePayload) SendResult {
				mu.Lock()
				sentTo = append(sentTo, target.Provider+":"+msg.CallID)
				mu.Unlock()
				return SendResult{Delivered: false, TokenInvalid: true}
			},
		},
	)

	d.DispatchCallWake(context.Background(), "u_bob", WakePayload{
		Type:   EventCallIncoming,
		CallID: "call_fanout_1",
	})

	if len(sentTo) != 2 {
		t.Fatalf("expected 2 registered provider sends (reserved apns skipped), got %v", sentTo)
	}
	if len(store.pruned) != 1 || store.pruned[0] != "fcm:tok_fcm_dead" {
		t.Fatalf("expected invalid fcm token pruned, got %v", store.pruned)
	}
	remaining, _ := store.FindByUserID(context.Background(), "u_bob")
	if len(remaining) != 2 {
		t.Fatalf("expected 2 remaining records (mipush + reserved apns), got %d", len(remaining))
	}
}
