package user

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"testing"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common/securetools"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/common/token"
	"github.com/openimsdk/openmeeting-server/pkg/rpcclient"
	"github.com/openimsdk/openmeeting-server/pkg/sessionrpc"
	sysConstant "github.com/openimsdk/protocol/constant"
	pbmeeting "github.com/openimsdk/protocol/openmeeting/meeting"
	pbuser "github.com/openimsdk/protocol/openmeeting/user"
	"github.com/openimsdk/tools/errs"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type secUserStorage struct {
	users       map[string]*model.User
	tokens      map[string]string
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
func (s *secUserStorage) StoreToken(_ context.Context, userID, userToken string) error {
	s.tokens[userID] = userToken
	return nil
}
func (s *secUserStorage) StoreTokenWithTTL(_ context.Context, userID, userToken string, _ time.Duration) error {
	s.tokens[userID] = userToken
	return nil
}
func (s *secUserStorage) GetToken(_ context.Context, userID string) (string, error) {
	tok, ok := s.tokens[userID]
	if !ok {
		return "", errs.ErrRecordNotFound.WrapMsg("token not found")
	}
	return tok, nil
}
func (s *secUserStorage) ClearUserToken(_ context.Context, userID string) error {
	delete(s.tokens, userID)
	return nil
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

func TestUserSecurity_DisabledLoginLegacyUpgradeLogoutIDORAndUpdatePassword(t *testing.T) {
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
		tokens: make(map[string]string),
	}
	meetingCli := &fakeCleanMeetingClient{}
	srv := &userServer{
		userStorageHandler: store,
		tokenVerify:        token.New(1, "user-test-secret"),
		meetingRpc:         &rpcclient.Meeting{Client: meetingCli},
	}

	// 1. Disabled user cannot log in.
	if _, err := srv.UserLogin(context.Background(), &pbuser.UserLoginReq{
		Account:  "acc_disabled",
		Password: "active123",
	}); err == nil {
		t.Fatalf("expected disabled account login to fail")
	}

	// 2. Legacy MD5 user can log in and is transparently upgraded to bcrypt.
	loginResp, err := srv.UserLogin(context.Background(), &pbuser.UserLoginReq{
		Account:  "acc_legacy",
		Password: legacyPass,
	})
	if err != nil || loginResp.Token == "" || loginResp.UserID != "u_legacy" {
		t.Fatalf("legacy login failed: resp=%+v err=%v", loginResp, err)
	}
	if securetools.IsLegacyHash(store.users["u_legacy"].Password) {
		t.Fatalf("expected legacy password hash to be upgraded to bcrypt on login")
	}
	if store.users["u_legacy"].SaltValue != "" {
		t.Fatalf("expected upgraded bcrypt user salt to be cleared, got %q", store.users["u_legacy"].SaltValue)
	}
	if !securetools.CheckPassword(legacyPass, store.users["u_legacy"].Password, store.users["u_legacy"].SaltValue) {
		t.Fatalf("upgraded bcrypt hash failed verification")
	}

	// 3. UserLogout rejects cross-user IDOR spoofing.
	if _, err := srv.UserLogout(userCtxWithOp("u_legacy"), &pbuser.LogoutReq{UserID: "u_disabled"}); err == nil {
		t.Fatalf("expected cross-user UserLogout to be rejected")
	}

	// 4. UpdateUserPassword rejects short password and cross-user IDOR, succeeds for self.
	if _, err := srv.UpdateUserPassword(userCtxWithOp("u_legacy"), &pbuser.UpdateUserPasswordReq{
		UserID:   "u_legacy",
		Password: "123",
	}); err == nil {
		t.Fatalf("expected short password update to be rejected")
	}
	if _, err := srv.UpdateUserPassword(userCtxWithOp("u_legacy"), &pbuser.UpdateUserPasswordReq{
		UserID:   "u_disabled",
		Password: "新密码123",
	}); err == nil {
		t.Fatalf("expected cross-user password update to be rejected")
	}
	if _, err := srv.UpdateUserPassword(userCtxWithOp("u_legacy"), &pbuser.UpdateUserPasswordReq{
		UserID:   "u_legacy",
		Password: "新密码123",
	}); err != nil {
		t.Fatalf("self UpdateUserPassword failed: %v", err)
	}
	if store.lastAccount != "acc_legacy" {
		t.Fatalf("expected UpdateProfile to pass account for cache invalidation, got %q", store.lastAccount)
	}
	if !securetools.CheckPassword("新密码123", store.users["u_legacy"].Password, store.users["u_legacy"].SaltValue) {
		t.Fatalf("expected updated password to verify")
	}

	// 4b. When HTTP gateway enforces current-password verification metadata, empty/wrong currentPassword or identical password must fail.
	verifyCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		sysConstant.OpUserID, "u_legacy",
		"cohavora-verify-current-password", "true",
		"cohavora-current-password", "",
	))
	if _, err := srv.UpdateUserPassword(verifyCtx, &pbuser.UpdateUserPasswordReq{
		UserID:   "u_legacy",
		Password: "another99",
	}); err == nil {
		t.Fatalf("expected missing currentPassword to be rejected")
	}
	wrongCurrCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		sysConstant.OpUserID, "u_legacy",
		"cohavora-verify-current-password", "true",
		"cohavora-current-password", "wrong-old",
	))
	if _, err := srv.UpdateUserPassword(wrongCurrCtx, &pbuser.UpdateUserPasswordReq{
		UserID:   "u_legacy",
		Password: "another99",
	}); err == nil {
		t.Fatalf("expected wrong currentPassword to be rejected")
	}
	samePwdCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		sysConstant.OpUserID, "u_legacy",
		"cohavora-verify-current-password", "true",
		"cohavora-current-password-bin", "新密码123",
	))
	if _, err := srv.UpdateUserPassword(samePwdCtx, &pbuser.UpdateUserPasswordReq{
		UserID:   "u_legacy",
		Password: "新密码123",
	}); err == nil {
		t.Fatalf("expected unchanged password to be rejected")
	}
	if _, err := srv.ChangePassword(userCtxWithOp("u_legacy"), &sessionrpc.ChangePasswordReq{UserID: "u_legacy", Password: "updated999", CurrentPassword: "错误口令"}); err == nil {
		t.Fatal("wrong current password accepted")
	}
	if _, err := srv.ChangePassword(userCtxWithOp("u_legacy"), &sessionrpc.ChangePasswordReq{
		UserID: "u_legacy", Password: "updated999", CurrentPassword: "新密码123",
	}); err != nil {
		t.Fatalf("UpdateUserPassword with verified currentPassword failed: %v", err)
	}
	if !securetools.CheckPassword("updated999", store.users["u_legacy"].Password, store.users["u_legacy"].SaltValue) {
		t.Fatalf("expected newly updated password to verify")
	}

	// 5. Self logout clears token.
	if _, err := srv.UserLogout(userCtxWithOp("u_legacy"), &pbuser.LogoutReq{UserID: ""}); err != nil {
		t.Fatalf("self UserLogout failed: %v", err)
	}
	if _, exists := store.tokens["u_legacy"]; exists {
		t.Fatalf("expected token deleted after logout")
	}
}
