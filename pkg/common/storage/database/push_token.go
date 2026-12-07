package database

import (
	"context"

	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
)

type PushTokenStore interface {
	Upsert(ctx context.Context, rec *model.PushDeviceToken) error
	Delete(ctx context.Context, userID, deviceID, provider string) error
	DeleteByUserID(ctx context.Context, userID string) error
	DeleteByProviderToken(ctx context.Context, provider, token string) error
	FindByUserID(ctx context.Context, userID string) ([]*model.PushDeviceToken, error)
}
