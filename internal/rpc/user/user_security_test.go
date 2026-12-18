package user

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"testing"

	"github.com/openimsdk/openmeeting-server/pkg/common/securetools"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/common/token"
	"github.com/openimsdk/openmeeting-server/pkg/rpcclient"
	"github.com/openimsdk/openmeeting-server/pkg/sessionrpc"
	sysConstant "github.com/openimsdk/protocol/constant"
	pbmeeting "github.com/openimsdk/protocol/openmeeting/meeting"
	"github.com/openimsdk/tools/errs"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type secUserStorage struct {
	users       map[string]*model.User
	lastAccount string
}

func (s *secUserStorage) FindWithError(_ context.Context, userIDs []string) ([]*model.User, error) {
	var out []*model.User
	for _, id := range userIDs {
		if u, ok := s.users[id]; ok {
			out = append(out, u)
		}
	}
	if len(out) != len(userIDs) {
		return nil, errs.ErrRecordNotFound.WrapMsg("userID not found")
	}
	return out, nil
}
func (s *secUserStorage) Create(_ context.Context, users []*model.User) error {
	for _, u := range users {
		s.users[u.UserID] = u
	}
	return nil
}
func (s *secUserStorage) GetByAccount(_ context.Context, account string) (*model.User, error) {
	for _, u := range s.users {
		if u.Account == account {
			return u, nil
		}
	}
	return nil, errs.ErrRecordNotFound.WrapMsg("account not found")
}
func (s *secUserStorage) GenerateUserID(_ context.Context) (string, error) { return "u_gen", nil }
func (s *secUserStorage) TakeByExactIdentifier(_ context.Context, id string) (*model.User, error) {
	return s.GetByAccount(context.Background(), id)
}
func (s *secUserStorage) FindByUserIDs(ctx context.Context, ids []string) ([]*model.User, error) {
	var out []*model.User
	for _, id := range ids {
		if u, ok := s.users[id]; ok {
			out = append(out, u)
		}
	}
	return out, nil
}
func (s *secUserStorage) UpdateProfile(_ context.Context, userID string, account string, update map[string]any) error {
	u, ok := s.users[userID]
	if !ok {
		return errs.ErrRecordNotFound
	}
	s.lastAccount = account
	if v, ok := update["password"].(string); ok {
		u.Password = v
	}
	if v, ok := update["salt_value"].(string); ok {
		u.SaltValue = v
	}
	return nil
}
func (s *secUserStorage) UpsertByAccount(_ context.Context, user *model.User) error {
	s.users[user.UserID] = user
	return nil
}
func (s *secUserStorage) SearchByPrefix(_ context.Context, _, _ string, _ []string, _, _ int64) ([]*model.User, int64, error) {
	return nil, 0, nil
}
func (s *secUserStorage) ListAll(_ context.Context, _ string, _, _ int64) ([]*model.User, int64, error) {
	return nil, 0, nil
}
func (s *secUserStorage) IncrementAuthEpoch(_ context.Context, userID string, _ string) (int64, error) {
	u, ok := s.users[userID]
	if !ok {
		return 0, errs.ErrRecordNotFound
	}
	u.AuthEpoch++
	return u.AuthEpoch, nil
}
func (s *secUserStorage) UpdateStatusAndBumpEpoch(_ context.Context, userID string, _ string, status int32) (int64, error) {
	u, ok := s.users[userID]
	if !ok {
		return 0, errs.ErrRecordNotFound
	}
	u.Status = status
	u.AuthEpoch++
	return u.AuthEpoch, nil
}

type fakeCleanMeetingClient struct {
	pbmeeting.MeetingServiceClient
	cleanedUsers []string
}

func (f *fakeCleanMeetingClient) CleanPreviousMeetings(_ context.Context, req *pbmeeting.CleanPreviousMeetingsReq, _ ...grpc.CallOption) (*pbmeeting.CleanPreviousMeetingsResp, error) {
	f.cleanedUsers = append(f.cleanedUsers, req.UserID)
	return &pbmeeting.CleanPreviousMeetingsResp{}, nil
}

func userCtxWithOp(userID string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs(sysConstant.OpUserID, userID))
}

func TestUserSecurity_DisabledLoginRejectMD5LogoutIDORAndUpdatePassword(t *testing.T) {
	legacyPass := "oldpass123"
	legacySalt := "LegacySalt000001"
	sum := md5.Sum([]byte(legacyPass + legacySalt))
	legacyHash := hex.EncodeToString(sum[:])

	bcryptHash, hashErr := securetools.HashPassword("active123")
	if hashErr != nil {
		panic(hashErr)
	}
	bcryptSalt := ""

	store := &secUserStorage{
		users: map[string]*model.User{
			"u_legacy": {
				UserID:    "u_legacy",
				Account:   "acc_legacy",
				Nickname:  "Legacy",
				Password:  legacyHash,
				SaltValue: legacySalt,
				Status:    model.UserStatusActive,
			},
			"u_disabled": {
				UserID:    "u_disabled",
				Account:   "acc_disabled",
				Nickname:  "Disabled",
				Password:  bcryptHash,
				SaltValue: bcryptSalt,
				Status:    model.UserStatusDisabled,
			},
		},
	}
	_, _, sessions := newTestSessionServer()
	meetingCli := &fakeCleanMeetingClient{}
	srv := &userServer{
		sessionStore: sessions, userStorageHandler: store,
		tokenVerify: token.New(1, "user-test-secret"),
		meetingRpc:  &rpcclient.Meeting{Client: meetingCli},
	}

	// 1. Disabled user cannot log in.
	if _, err := srv.LoginWithSession(context.Background(), &sessionrpc.LoginWithSessionReq{DeviceID: "test",
		Account:  "acc_disabled",
		Password: "active123",
	}); err == nil {
		t.Fatalf("expected disabled account login to fail")
	}

	if _, err := srv.LoginWithSession(context.Background(), &sessionrpc.LoginWithSessionReq{Account: "acc_legacy", Password: legacyPass, DeviceID: "test"}); err == nil || store.users["u_legacy"].Password != legacyHash {
		t.Fatal("MD5 accepted or modified")
	}
	store.users["u_legacy"].Password = bcryptHash
	ctx := userCtxWithOp("u_legacy")
	if _, err := srv.LogoutSession(ctx, &sessionrpc.LogoutSessionReq{UserID: "u_disabled", SessionID: "test"}); err == nil {
		t.Fatal("foreign logout")
	}
	for _, req := range []sessionrpc.ChangePasswordReq{
		{UserID: "u_disabled", Password: "updated999", CurrentPassword: "active123"},
		{Password: "short", CurrentPassword: "active123"},
		{Password: "updated999"},
		{Password: "active123", CurrentPassword: "active123"},
	} {
		if _, err := srv.ChangePassword(ctx, &req); err == nil {
			t.Fatal("invalid password change accepted")
		}
	}
	if _, err := srv.ChangePassword(userCtxWithOp("u_legacy"), &sessionrpc.ChangePasswordReq{UserID: "u_legacy", Password: "updated999", CurrentPassword: "错误口令"}); err == nil {
		t.Fatal("wrong current password accepted")
	}
	if _, err := srv.ChangePassword(userCtxWithOp("u_legacy"), &sessionrpc.ChangePasswordReq{
		UserID: "u_legacy", Password: "updated999", CurrentPassword: "active123",
	}); err != nil {
		t.Fatalf("UpdateUserPassword with verified currentPassword failed: %v", err)
	}
	if !securetools.CheckPassword("updated999", store.users["u_legacy"].Password, store.users["u_legacy"].SaltValue) {
		t.Fatalf("expected newly updated password to verify")
	}

	if _, err := srv.LogoutSession(ctx, &sessionrpc.LogoutSessionReq{}); err == nil {
		t.Fatal("empty logout accepted")
	}
}
