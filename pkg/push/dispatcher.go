package push

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/database"
	"github.com/openimsdk/tools/log"
)

const defaultDispatchTimeout = 5 * time.Second

type Dispatcher struct {
	enabled   bool
	timeout   time.Duration
	store     database.PushTokenStore
	providers map[string]Provider
}

func NewDispatcher(cfg config.PushConfig, store database.PushTokenStore) (*Dispatcher, error) {
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = defaultDispatchTimeout
	}
	if !cfg.Enable {
		return &Dispatcher{
			enabled:   false,
			timeout:   timeout,
			store:     store,
			providers: map[string]Provider{},
		}, nil
	}

	httpClient := &http.Client{Timeout: timeout}
	providers := make(map[string]Provider)

	if cfg.MiPush.Enable {
		p, err := NewMiPushProvider(cfg.MiPush, httpClient)
		if err != nil {
			return nil, err
		}
		providers[ProviderMiPush] = p
	}
	if cfg.FCM.Enable {
		p, err := NewFCMProvider(cfg.FCM, httpClient)
		if err != nil {
			return nil, err
		}
		providers[ProviderFCM] = p
	}
	if cfg.Webhook.Enable && strings.TrimSpace(cfg.Webhook.URL) != "" {
		p, err := NewWebhookProvider(cfg.Webhook, httpClient)
		if err != nil {
			return nil, err
		}
		providers[ProviderWebhook] = p
	}

	return &Dispatcher{
		enabled:   true,
		timeout:   timeout,
		store:     store,
		providers: providers,
	}, nil
}

func NewDispatcherWithProviders(store database.PushTokenStore, timeout time.Duration, providers ...Provider) *Dispatcher {
	if timeout <= 0 {
		timeout = defaultDispatchTimeout
	}
	reg := make(map[string]Provider, len(providers))
	for _, p := range providers {
		if p != nil && p.Name() != "" {
			reg[strings.ToLower(p.Name())] = p
		}
	}
	return &Dispatcher{
		enabled:   true,
		timeout:   timeout,
		store:     store,
		providers: reg,
	}
}

func (d *Dispatcher) Enabled() bool {
	return d != nil && d.enabled
}

func (d *Dispatcher) DispatchCallWake(ctx context.Context, userID string, msg WakePayload) {
	if d == nil || !d.enabled || d.store == nil || userID == "" || msg.CallID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()

	targets, err := d.store.FindByUserID(runCtx, userID)
	if err != nil {
		log.ZWarn(runCtx, "find push targets failed", err, "userID", userID, "eventType", msg.Type, "callID", msg.CallID)
		return
	}
	if len(targets) == 0 {
		return
	}

	var wg sync.WaitGroup
	for _, t := range targets {
		if t == nil {
			continue
		}
		providerKey := strings.ToLower(strings.TrimSpace(t.Provider))
		provider, ok := d.providers[providerKey]
		if !ok {
			// Reserved or disabled vendor providers are skipped cleanly without blocking others.
			continue
		}
		target := t
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := provider.Send(runCtx, target, msg)
			if res.TokenInvalid {
				cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = d.store.DeleteByProviderToken(cleanupCtx, target.Provider, target.Token)
				cleanupCancel()
				log.ZInfo(runCtx, "pruned invalid push token", "userID", userID, "deviceID", target.DeviceID, "provider", target.Provider, "callID", msg.CallID)
				return
			}
			if !res.Delivered && res.Err != nil {
				log.ZWarn(runCtx, "push wake delivery failed", res.Err, "userID", userID, "deviceID", target.DeviceID, "provider", target.Provider, "eventType", msg.Type, "callID", msg.CallID)
				return
			}
			if res.Delivered {
				log.ZDebug(runCtx, "push wake delivered", "userID", userID, "deviceID", target.DeviceID, "provider", target.Provider, "eventType", msg.Type, "callID", msg.CallID)
			}
		}()
	}
	wg.Wait()
}
