package controller

import (
	"context"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common/cachekey"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/cache"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/redis/go-redis/v9"
)

type spyTx struct{}

func (spyTx) Transaction(ctx context.Context, fn func(ctx context.Context) error) error {
	return fn(ctx)
}

type spyUserDB struct {
	created  []*model.User
	upserted *model.User
}

func (s *spyUserDB) Create(_ context.Context, users []*model.User) error {
	s.created = append(s.created, users...)
	return nil
}
func (s *spyUserDB) Take(_ context.Context, _ string) (*model.User, error)          { return nil, nil }
func (s *spyUserDB) TakeByAccount(_ context.Context, _ string) (*model.User, error) { return nil, nil }
func (s *spyUserDB) TakeByExactIdentifier(_ context.Context, _ string) (*model.User, error) {
	return nil, nil
}
func (s *spyUserDB) FindByUserIDs(_ context.Context, _ []string) ([]*model.User, error) {
	return nil, nil
}
func (s *spyUserDB) UpdateProfile(_ context.Context, _ string, _ map[string]any) error { return nil }
func (s *spyUserDB) UpsertByAccount(_ context.Context, u *model.User) error {
	s.upserted = u
	return nil
}
func (s *spyUserDB) SearchByPrefix(_ context.Context, _, _ string, _ []string, _, _ int64) ([]*model.User, int64, error) {
	return nil, 0, nil
}
func (s *spyUserDB) ListAll(_ context.Context, _ string, _, _ int64) ([]*model.User, int64, error) {
	return nil, 0, nil
}
func (s *spyUserDB) IncrementAuthEpoch(_ context.Context, _ string) (int64, error) { return 1, nil }
func (s *spyUserDB) UpdateStatusAndBumpEpoch(_ context.Context, _ string, _ int32) (int64, error) {
	return 1, nil
}

type spyUserCache struct {
	keys        []string
	deletedKeys *[]string
}

func (s *spyUserCache) ExecDel(_ context.Context, _ ...bool) error {
	*s.deletedKeys = append(*s.deletedKeys, s.keys...)
	return nil
}
func (s *spyUserCache) DelKey(_ context.Context, key string) error {
	*s.deletedKeys = append(*s.deletedKeys, key)
	return nil
}
func (s *spyUserCache) AddKeys(keys ...string)           { s.keys = append(s.keys, keys...) }
func (s *spyUserCache) ClearKeys()                       { s.keys = nil }
func (s *spyUserCache) GetPreDelKeys() []string          { return s.keys }
func (s *spyUserCache) SetRawRedisClient(redis.UniversalClient) {}
func (s *spyUserCache) Copy() cache.Meta {
	cp := make([]string, len(s.keys))
	copy(cp, s.keys)
	return &spyUserCache{keys: cp, deletedKeys: s.deletedKeys}
}
func (s *spyUserCache) NewCache() cache.User {
	cp := make([]string, len(s.keys))
	copy(cp, s.keys)
	return &spyUserCache{keys: cp, deletedKeys: s.deletedKeys}
}
func (s *spyUserCache) GetUsersInfo(_ context.Context, _ []string) ([]*model.User, error) {
	return nil, nil
}
func (s *spyUserCache) DelUsersInfo(userIDs ...string) cache.User {
	next := s.NewCache()
	for _, id := range userIDs {
		if id != "" {
			next.AddKeys(cachekey.GetUserInfoKey(id))
		}
	}
	return next
}
func (s *spyUserCache) DelUsersByAccount(accounts ...string) cache.User {
	next := s.NewCache()
	for _, acc := range accounts {
		if acc != "" {
			next.AddKeys(cachekey.GetUserAccountInfoKey(acc))
		}
	}
	return next
}
func (s *spyUserCache) GetUserByAccount(_ context.Context, _ string) (*model.User, error) {
	return nil, nil
}
func (s *spyUserCache) CacheUserToken(_ context.Context, _, _ string) error { return nil }
func (s *spyUserCache) CacheUserTokenWithTTL(_ context.Context, _, _ string, _ time.Duration) error {
	return nil
}
func (s *spyUserCache) GetUserToken(_ context.Context, _ string) (string, error) {
	return "", nil
}
func (s *spyUserCache) ClearUserToken(_ context.Context, _ string) error { return nil }
func (s *spyUserCache) GenerateUserID(_ context.Context) (string, error) { return "u1", nil }

func TestUserStorageManager_InvalidatesDistinctUserIDAndAccountCacheKeys(t *testing.T) {
	var deleted []string
	uc := &spyUserCache{deletedKeys: &deleted}
	mgr := NewUser(&spyUserDB{}, uc, spyTx{})

	if err := mgr.Create(context.Background(), []*model.User{{UserID: "u_1", Account: "alice"}}); err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	sort.Strings(deleted)
	want := []string{
		cachekey.GetUserAccountInfoKey("alice"),
		cachekey.GetUserInfoKey("u_1"),
	}
	sort.Strings(want)
	if !reflect.DeepEqual(deleted, want) {
		t.Fatalf("Create deleted keys = %v, want %v", deleted, want)
	}

	deleted = nil
	if err := mgr.UpdateProfile(context.Background(), "u_1", "alice", map[string]any{"nickname": "Alice"}); err != nil {
		t.Fatalf("UpdateProfile failed: %v", err)
	}
	sort.Strings(deleted)
	if !reflect.DeepEqual(deleted, want) {
		t.Fatalf("UpdateProfile deleted keys = %v, want %v", deleted, want)
	}

	deleted = nil
	if err := mgr.UpsertByAccount(context.Background(), &model.User{UserID: "u_1", Account: "alice"}); err != nil {
		t.Fatalf("UpsertByAccount failed: %v", err)
	}
	sort.Strings(deleted)
	if !reflect.DeepEqual(deleted, want) {
		t.Fatalf("UpsertByAccount deleted keys = %v, want %v", deleted, want)
	}
}
