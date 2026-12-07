package push

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
)

type WebhookProvider struct {
	cfg        config.WebhookPushConfig
	httpClient *http.Client
}

func NewWebhookProvider(cfg config.WebhookPushConfig, client *http.Client) (*WebhookProvider, error) {
	cfg.URL = strings.TrimSpace(cfg.URL)
	cfg.Secret = strings.TrimSpace(cfg.Secret)
	if cfg.URL == "" {
		return nil, fmt.Errorf("webhook push url is required")
	}
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	return &WebhookProvider{
		cfg:        cfg,
		httpClient: client,
	}, nil
}

func (p *WebhookProvider) Name() string {
	return ProviderWebhook
}

func (p *WebhookProvider) Send(ctx context.Context, target *model.PushDeviceToken, msg WakePayload) SendResult {
	if target == nil || strings.TrimSpace(target.Token) == "" {
		return SendResult{TokenInvalid: true, Err: fmt.Errorf("webhook empty target token")}
	}
	bodyBytes, err := json.Marshal(map[string]any{
		"deviceID": target.DeviceID,
		"platform": target.Platform,
		"provider": target.Provider,
		"payload": WakePayload{
			Type:        msg.Type,
			CallID:      msg.CallID,
			ExpiresAtMs: msg.ExpiresAtMs,
		},
	})
	if err != nil {
		return SendResult{Err: fmt.Errorf("marshal webhook payload: %w", err)}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.URL, bytes.NewReader(bodyBytes))
	if err != nil {
		return SendResult{Err: fmt.Errorf("create webhook request: %w", err)}
	}
	req.Header.Set("Content-Type", "application/json")
	if p.cfg.Secret != "" {
		req.Header.Set("X-Cohavora-Push-Secret", p.cfg.Secret)
	}

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return SendResult{Err: fmt.Errorf("send webhook request: %w", err)}
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, maxProviderResponseBytes))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var ack struct {
			TokenInvalid bool `json:"tokenInvalid"`
		}
		if len(respBytes) > 0 && json.Unmarshal(respBytes, &ack) == nil && ack.TokenInvalid {
			return SendResult{Delivered: false, TokenInvalid: true, ProviderCode: strconv.Itoa(resp.StatusCode)}
		}
		return SendResult{Delivered: true, ProviderCode: strconv.Itoa(resp.StatusCode)}
	}
	tokenInvalid := resp.StatusCode == http.StatusGone || resp.StatusCode == http.StatusNotFound
	return SendResult{
		Delivered:    false,
		TokenInvalid: tokenInvalid,
		ProviderCode: strconv.Itoa(resp.StatusCode),
		Err:          fmt.Errorf("webhook returned status=%d", resp.StatusCode),
	}
}
