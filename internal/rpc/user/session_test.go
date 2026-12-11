package user

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/openmeeting-server/pkg/common/securetools"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/cache"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/common/token"
	"github.com/openimsdk/openmeeting-server/pkg/sessionrpc"
	pbuser "github.com/openimsdk/protocol/openmeeting/user"
	"github.com/openimsdk/tools/errs"
)

type memSessionUserStore struct {
	mu     sync.Mutex
	byID   map[string]*model.User
	byAcc  map[string]*model.User
	tokens map[string]string
	seq    int64
}

func newMemSessionUserStore() *memSessionUserStore {
	return &memSessionUserStore{
		byID:   make(map[string]*model.User),
		byAcc:  make(map[string]*model.User),
		tokens: make(map[string]string),
	}
}

func (m *memSessionUserStore) FindWithError(_ context.Context, userIDs []string) ([]*model.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*model.User
	for _, id := range userIDs {
		u, ok := m.byID[id]
		if !ok {
			return nil, errs.ErrRecordNotFound.WrapMsg("not found")
		}
		cp := *u
		out = append(out, &cp)
	}
	return out, nil
}
func (m *memSessionUserStore) Create(_ context.Context, users []*model.User) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, u := range users {
		cp := *u
		m.byID[u.UserID] = &cp
		m.byAcc[u.Account] = &cp
	}
	return nil
}
func (m *memSessionUserStore) GetByAccount(_ context.Context, account string) (*model.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.byAcc[account]
	if !ok {
		return nil, errs.ErrRecordNotFound.WrapMsg("not found")
	}
	cp := *u
	return &cp, nil
}
func (m *memSessionUserStore) StoreToken(_ context.Context, userID, userToken string) error {
	return m.StoreTokenWithTTL(context.Background(), userID, userToken, time.Hour)
}
func (m *memSessionUserStore) StoreTokenWithTTL(_ context.Context, userID, userToken string, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tokens[userID] = userToken
	return nil
}
func (m *memSessionUserStore) GetToken(_ context.Context, userID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tokens[userID], nil
}
func (m *memSessionUserStore) ClearUserToken(_ context.Context, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.tokens, userID)
	return nil
}
func (m *memSessionUserStore) GenerateUserID(_ context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	return "10000", nil
}
func (m *memSessionUserStore) TakeByExactIdentifier(_ context.Context, identifier string) (*model.User, error) {
	return m.GetByAccount(context.Background(), identifier)
}
func (m *memSessionUserStore) FindByUserIDs(ctx context.Context, userIDs []string) ([]*model.User, error) {
	return m.FindWithError(ctx, userIDs)
}
func (m *memSessionUserStore) UpdateProfile(_ context.Context, userID string, _ string, update map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.byID[userID]
	if !ok {
		return errs.ErrRecordNotFound.WrapMsg("not found")
	}
	if p, ok := update["password"].(string); ok {
		u.Password = p
	}
	if s, ok := update["salt_value"].(string); ok {
		u.SaltValue = s
	}
	return nil
}
func (m *memSessionUserStore) UpsertByAccount(_ context.Context, user *model.User) error {
	return m.Create(context.Background(), []*model.User{user})
}
func (m *memSessionUserStore) SearchByPrefix(_ context.Context, _ string, _ string, _ []string, _, _ int64) ([]*model.User, int64, error) {
	return nil, 0, nil
}
func (m *memSessionUserStore) ListAll(_ context.Context, _ string, _, _ int64) ([]*model.User, int64, error) {
	return nil, 0, nil
}
func (m *memSessionUserStore) IncrementAuthEpoch(_ context.Context, userID string, _ string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.byID[userID]
	if !ok {
		return 0, errs.ErrRecordNotFound.WrapMsg("not found")
	}
	u.AuthEpoch++
	return u.AuthEpoch, nil
}
func (m *memSessionUserStore) UpdateStatusAndBumpEpoch(_ context.Context, userID string, _ string, status int32) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.byID[userID]
	if !ok {
		return 0, errs.ErrRecordNotFound.WrapMsg("not found")
	}
	u.Status = status
	u.AuthEpoch++
	return u.AuthEpoch, nil
}

type memSessionController struct {
	mu       sync.Mutex
	sessions map[string]*model.UserSession
	grace    map[string]*cache.RefreshGracePayload
	locks    map[string]string
}

func newMemSessionController() *memSessionController {
	return &memSessionController{
		sessions: make(map[string]*model.UserSession),
		grace:    make(map[string]*cache.RefreshGracePayload),
		locks:    make(map[string]string),
	}
}

func (m *memSessionController) Create(_ context.Context, s *model.UserSession, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *s
	m.sessions[cp.SessionID] = &cp
	return nil
}
func (m *memSessionController) TakeBySessionID(_ context.Context, sessionID string) (*model.UserSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[sessionID]
	if !ok {
		return nil, errs.ErrRecordNotFound.WrapMsg("not found")
	}
	cp := *s
	return &cp, nil
}
func (m *memSessionController) TakeByRefreshHash(_ context.Context, rtHash string) (*model.UserSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s.RefreshTokenHash == rtHash {
			cp := *s
			return &cp, nil
		}
	}
	return nil, errs.ErrRecordNotFound.WrapMsg("not found")
}
func (m *memSessionController) TakeByPrevRefreshHash(_ context.Context, prevRtHash string) (*model.UserSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s.PrevRefreshTokenHash == prevRtHash {
			cp := *s
			return &cp, nil
		}
	}
	return nil, errs.ErrRecordNotFound.WrapMsg("not found")
}
func (m *memSessionController) ListActiveByUserID(_ context.Context, userID string) ([]*model.UserSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*model.UserSession
	for _, s := range m.sessions {
		if s.UserID == userID && s.Status == model.SessionStatusActive {
			cp := *s
			out = append(out, &cp)
		}
	}
	return out, nil
}
func (m *memSessionController) ListActiveByUserAndGroup(_ context.Context, userID, platformGroup string) ([]*model.UserSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*model.UserSession
	for _, s := range m.sessions {
		if s.UserID == userID && s.PlatformGroup == platformGroup && s.Status == model.SessionStatusActive {
			cp := *s
			out = append(out, &cp)
		}
	}
	return out, nil
}
func (m *memSessionController) CASRotateRefresh(
	_ context.Context,
	sessionID string,
	expectedVersion int64,
	expectedCurHash string,
	newHash string,
	rotatedAtMs int64,
	graceUntilMs int64,
	newExpiresAtMs int64,
	newExpireAt time.Time,
	newAccessJTI string,
	unackedRotations int32,
	userAuthEpoch int64,
	clientIP string,
	_ time.Duration,
	_ int64,
) (*model.UserSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[sessionID]
	if !ok {
		return nil, errs.ErrRecordNotFound.WrapMsg("not found")
	}
	if s.TokenVersion != expectedVersion || s.RefreshTokenHash != expectedCurHash {
		return nil, errs.ErrRecordNotFound.WrapMsg("cas conflict")
	}
	s.PrevRefreshTokenHash = s.RefreshTokenHash
	s.RefreshTokenHash = newHash
	s.PrevRotatedAtMs = rotatedAtMs
	s.GraceUntilMs = graceUntilMs
	s.TokenVersion++
	s.CurrentVerAcked = false
	s.UnackedRotations = unackedRotations
	s.UserAuthEpoch = userAuthEpoch
	s.AccessJTI = newAccessJTI
	s.LastActiveAtMs = rotatedAtMs
	s.LastIP = clientIP
	s.ExpiresAtMs = newExpiresAtMs
	s.ExpireAt = newExpireAt
	cp := *s
	return &cp, nil
}
func (m *memSessionController) MarkCurrentVerAcked(_ context.Context, sessionID string, tokenVersion int64, _ *cache.SessionCacheEntry, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[sessionID]; ok && s.TokenVersion == tokenVersion {
		s.CurrentVerAcked = true
		s.UnackedRotations = 0
	}
	return nil
}
func (m *memSessionController) RevokeBySessionIDs(_ context.Context, _ string, sessionIDs []string, reason string, revokedAtMs int64, expireAt time.Time, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	set := make(map[string]bool, len(sessionIDs))
	for _, id := range sessionIDs {
		set[id] = true
	}
	for _, s := range m.sessions {
		if set[s.SessionID] && s.Status == model.SessionStatusActive {
			s.Status = model.SessionStatusRevoked
			s.RevokedReason = reason
			s.RevokedAtMs = revokedAtMs
			s.ExpireAt = expireAt
		}
	}
	return nil
}
func (m *memSessionController) RevokeAllByUserID(_ context.Context, userID string, reason string, revokedAtMs int64, expireAt time.Time, _ time.Duration) ([]*model.UserSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var revoked []*model.UserSession
	for _, s := range m.sessions {
		if s.UserID == userID && s.Status == model.SessionStatusActive {
			s.Status = model.SessionStatusRevoked
			s.RevokedReason = reason
			s.RevokedAtMs = revokedAtMs
			s.ExpireAt = expireAt
			cp := *s
			revoked = append(revoked, &cp)
		}
	}
	return revoked, nil
}
func (m *memSessionController) SyncSessionCache(_ context.Context, _ *model.UserSession, _ time.Duration, _ int64) error {
	return nil
}
func (m *memSessionController) SyncUserEpochCache(_ context.Context, _ string, _ int64, _ int32, _ time.Duration) error {
	return nil
}
func (m *memSessionController) SaveRefreshGrace(_ context.Context, prevRtHash string, payload *cache.RefreshGracePayload, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *payload
	m.grace[prevRtHash] = &cp
	return nil
}
func (m *memSessionController) LoadRefreshGrace(_ context.Context, prevRtHash string) (*cache.RefreshGracePayload, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.grace[prevRtHash]
	if !ok {
		return nil, errs.ErrRecordNotFound.WrapMsg("not found")
	}
	cp := *p
	return &cp, nil
}
func (m *memSessionController) DeleteRefreshGrace(_ context.Context, prevRtHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.grace, prevRtHash)
	return nil
}
func (m *memSessionController) AcquireRefreshLock(_ context.Context, sessionID, lockToken string, _ time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, busy := m.locks[sessionID]; busy && cur != "" {
		return false, nil
	}
	m.locks[sessionID] = lockToken
	return true, nil
}
func (m *memSessionController) ReleaseRefreshLock(_ context.Context, sessionID, lockToken string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locks[sessionID] == lockToken {
		delete(m.locks, sessionID)
	}
	return nil
}

func newTestSessionServer() (*userServer, *memSessionUserStore, *memSessionController) {
	userStore := newMemSessionUserStore()
	hash, hashErr := securetools.HashPassword("123456")
	if hashErr != nil {
		panic(hashErr)
	}
	salt := ""
	_ = userStore.Create(context.Background(), []*model.User{
		{
			UserID:    "10000",
			Account:   "10000",
			Nickname:  "Alice",
			Password:  hash,
			SaltValue: salt,
			Status:    model.UserStatusActive,
		},
	})
	sessStore := newMemSessionController()
	tokCfg := (config.TokenConfig{
		Secret:                    "test-session-secret",
		AccessExpireSeconds:       7200,
		RefreshExpireDays:         30,
		MaxSessionLifetimeDays:    180,
		RefreshGraceSeconds:       60,
		AccessVersionGraceSeconds: 30,
	}).Normalized("test-session-secret", 1)
	srv := &userServer{
		userStorageHandler: userStore,
		sessionStore:       sessStore,
		tokenVerify: token.NewWithOptions(token.TokenOptions{
			Secret:  tokCfg.Secret,
			Expires: time.Duration(tokCfg.AccessExpireSeconds) * time.Second,
		}),
		config: &Config{
			Rpc: config.User{
				Token: tokCfg,
			},
		},
	}
	return srv, userStore, sessStore
}

func assertSessionCode(t *testing.T, err error, want int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error code %d, got nil", want)
	}
	ce, ok := errs.Unwrap(err).(errs.CodeError)
	if !ok || ce.Code() != want {
		t.Fatalf("expected error code %d, got %v", want, err)
	}
}

func TestSessionLifecycleCoexistenceGraceAndReuseDefense(t *testing.T) {
	ctx := context.Background()
	srv, _, sessStore := newTestSessionServer()

	// 1. Login on Windows + Android -> both coexist across platform groups.
	win1, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account:    "10000",
		Password:   "123456",
		DeviceID:   "dev_win_1",
		DeviceName: "WinPC",
		Platform:   "windows",
	})
	if err != nil {
		t.Fatalf("win1 login failed: %v", err)
	}
	if !strings.HasPrefix(win1.RefreshToken, "rt_") || win1.SessionID == "" || len(win1.ActiveSessions) != 1 {
		t.Fatalf("unexpected win1 login resp: %+v", win1)
	}

	and1, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account:    "10000",
		Password:   "123456",
		DeviceID:   "dev_and_1",
		DeviceName: "Pixel",
		Platform:   "android",
	})
	if err != nil {
		t.Fatalf("and1 login failed: %v", err)
	}
	if len(and1.ActiveSessions) != 2 {
		t.Fatalf("expected Windows+Android coexistence (2 active sessions), got %d", len(and1.ActiveSessions))
	}

	// 2. Second Windows device kicks dev_win_1, leaves Android active.
	win2, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account:    "10000",
		Password:   "123456",
		DeviceID:   "dev_win_2",
		DeviceName: "WinLaptop",
		Platform:   "windows",
	})
	if err != nil {
		t.Fatalf("win2 login failed: %v", err)
	}
	if len(win2.ActiveSessions) != 2 {
		t.Fatalf("expected win2 + and1 active (2), got %d", len(win2.ActiveSessions))
	}
	_, err = srv.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: win1.AccessToken})
	assertSessionCode(t, err, servererrs.KickOffMeetingError)
	if _, err := srv.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: and1.AccessToken}); err != nil {
		t.Fatalf("expected Android session undisturbed after Desktop kick, got %v", err)
	}

	// 3. Rotate Android RT1 -> RT2; repeating RT1 inside 60s grace returns identical RT2/AT2.
	rot1, err := srv.RefreshToken(ctx, &sessionrpc.RefreshTokenReq{
		RefreshToken: and1.RefreshToken,
		DeviceID:     "dev_and_1",
		Platform:     "android",
	})
	if err != nil || rot1.TokenVersion != 2 || rot1.RefreshToken == and1.RefreshToken {
		t.Fatalf("first rotation failed: err=%v resp=%+v", err, rot1)
	}
	graceRetry, err := srv.RefreshToken(ctx, &sessionrpc.RefreshTokenReq{
		RefreshToken: and1.RefreshToken,
		DeviceID:     "dev_and_1",
		Platform:     "android",
	})
	if err != nil || graceRetry.RefreshToken != rot1.RefreshToken || graceRetry.AccessToken != rot1.AccessToken {
		t.Fatalf("expected identical tokens inside 60s grace window, got err=%v resp=%+v", err, graceRetry)
	}

	// 4. Expire grace while CurrentVerAcked == false (lost response recovery): allows safe recovery rotation to ver=3.
	sessStore.mu.Lock()
	sessStore.sessions[and1.SessionID].GraceUntilMs = time.Now().Add(-time.Minute).UnixMilli()
	delete(sessStore.grace, token.HashRefreshToken(and1.RefreshToken))
	sessStore.mu.Unlock()

	recovered, err := srv.RefreshToken(ctx, &sessionrpc.RefreshTokenReq{
		RefreshToken: and1.RefreshToken,
		DeviceID:     "dev_and_1",
		Platform:     "android",
	})
	if err != nil || recovered.TokenVersion != 3 {
		t.Fatalf("expected unacked recovery rotation to v3, got err=%v resp=%+v", err, recovered)
	}

	// 5. Using AT3 marks CurrentVerAcked=true; afterward reusing old RT2 outside grace triggers reuse defense.
	if _, err := srv.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: recovered.AccessToken}); err != nil {
		t.Fatalf("ValidateAccessToken AT3 failed: %v", err)
	}
	sessStore.mu.Lock()
	sessStore.sessions[and1.SessionID].GraceUntilMs = time.Now().Add(-time.Minute).UnixMilli()
	delete(sessStore.grace, token.HashRefreshToken(rot1.RefreshToken))
	sessStore.mu.Unlock()

	_, reuseErr := srv.RefreshToken(ctx, &sessionrpc.RefreshTokenReq{
		RefreshToken: rot1.RefreshToken,
		DeviceID:     "dev_and_1",
		Platform:     "android",
	})
	assertSessionCode(t, reuseErr, servererrs.RefreshTokenReuseError)
	_, errAfterReuse := srv.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: recovered.AccessToken})
	assertSessionCode(t, errAfterReuse, servererrs.RefreshTokenReuseError)
}

func TestUpdateUserPassword3AAndAccountDisabledRevocation(t *testing.T) {
	ctx := context.Background()
	srv, _, sessStore := newTestSessionServer()

	win, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account: "10000", Password: "123456", DeviceID: "dev_w", Platform: "windows",
	})
	if err != nil {
		t.Fatalf("win login failed: %v", err)
	}
	and, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account: "10000", Password: "123456", DeviceID: "dev_a", Platform: "android",
	})
	if err != nil {
		t.Fatalf("android login failed: %v", err)
	}

	// Option 3A: UpdateUserPassword revokes ALL sessions (including initiator) and bumps auth_epoch.
	if _, err := srv.UpdateUserPassword(userCtxWithOp("10000"), &pbuser.UpdateUserPasswordReq{
		UserID:   "10000",
		Password: "newpass1",
	}); err != nil {
		t.Fatalf("UpdateUserPassword failed: %v", err)
	}
	if active, _ := sessStore.ListActiveByUserID(ctx, "10000"); len(active) != 0 {
		t.Fatalf("expected 0 active sessions after password change 3A, got %d", len(active))
	}
	_, err = srv.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: win.AccessToken})
	assertSessionCode(t, err, servererrs.PasswordChangedError)
	_, err = srv.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: and.AccessToken})
	assertSessionCode(t, err, servererrs.PasswordChangedError)
	_, err = srv.RefreshToken(ctx, &sessionrpc.RefreshTokenReq{RefreshToken: win.RefreshToken, DeviceID: "dev_w", Platform: "windows"})
	assertSessionCode(t, err, servererrs.PasswordChangedError)

	// Re-login with new password succeeds, then SetUserAccountStatus(Disabled) revokes all immediately.
	relogin, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account: "10000", Password: "newpass1", DeviceID: "dev_w", Platform: "windows",
	})
	if err != nil {
		t.Fatalf("relogin failed: %v", err)
	}
	if _, err := srv.SetUserAccountStatus(ctx, &sessionrpc.SetUserAccountStatusReq{
		UserID: "10000",
		Status: model.UserStatusDisabled,
	}); err != nil {
		t.Fatalf("SetUserAccountStatus failed: %v", err)
	}
	_, err = srv.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: relogin.AccessToken})
	assertSessionCode(t, err, servererrs.AccountDisabledError)
	_, err = srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account: "10000", Password: "newpass1", DeviceID: "dev_w", Platform: "windows",
	})
	assertSessionCode(t, err, servererrs.AccountDisabledError)
}

func TestConcurrentGroupLoginAndLockedRefreshChecks(t *testing.T) {
	srv, users, store := newTestSessionServer()
	ctx := context.Background()
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, device := range []string{"dev1", "dev2"} {
		go func(d string) {
			<-start
			_, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{Account: "10000", Password: "123456", DeviceID: d, Platform: "windows"})
			results <- err
		}(device)
	}
	close(start)
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	active, err := store.ListActiveByUserID(ctx, "10000")
	if err != nil || len(active) != 1 {
		t.Fatalf("active count %d", len(active))
	}
	login, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{Account: "10000", Password: "123456", DeviceID: "dev", Platform: "android"})
	if err != nil {
		t.Fatal(err)
	}
	req := &sessionrpc.RefreshTokenReq{DeviceID: "dev", RefreshToken: login.RefreshToken}
	for _, platform := range []string{"", "unknown", "windows"} {
		req.Platform = platform
		if _, err = srv.RefreshToken(ctx, req); err == nil {
			t.Fatal("accepted mismatched platform")
		}
	}
	req.Platform = "android"
	if _, err = srv.RefreshToken(ctx, req); err != nil {
		t.Fatal(err)
	}
	sess, _ := store.TakeBySessionID(ctx, login.SessionID)
	if _, err = srv.rotateWithLock(ctx, sess, "obsolete-hash", "dev", "android", ""); err == nil {
		t.Fatal("obsolete hash rotated")
	}
	users.byID["10000"].AuthEpoch++
	if _, err = srv.RefreshToken(ctx, req); err == nil {
		t.Fatal("served grace across changed epoch")
	}
	users.byID["10000"].AuthEpoch--
	store.sessions[login.SessionID].GraceUntilMs = 0
	store.sessions[login.SessionID].UnackedRotations = 2
	if _, err = srv.RefreshToken(ctx, req); err == nil {
		t.Fatal("unbounded recovery")
	}
}

func TestConcurrentRefreshSharesCurrentPairAndHonorsCancellation(t *testing.T) {
	srv, _, store := newTestSessionServer()
	ctx := context.Background()
	login, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{Account: "10000", Password: "123456", DeviceID: "dev", Platform: "android"})
	if err != nil {
		t.Fatal(err)
	}
	req := &sessionrpc.RefreshTokenReq{RefreshToken: login.RefreshToken, DeviceID: "dev", Platform: "android"}
	start := make(chan struct{})
	type result struct {
		p   *sessionrpc.RefreshTokenResp
		err error
	}
	done := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() { <-start; p, err := srv.RefreshToken(ctx, req); done <- result{p, err} }()
	}
	close(start)
	a, b := <-done, <-done
	if a.err != nil || b.err != nil || a.p.RefreshToken != b.p.RefreshToken || a.p.TokenVersion != 2 {
		t.Fatal("concurrent refresh did not return the same rotation", a.err, b.err)
	}
	ok, err := store.AcquireRefreshLock(ctx, login.SessionID, "held", time.Second)
	if !ok || err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = srv.RefreshToken(cancelled, req); err != context.Canceled {
		t.Fatal("cancelled waiter returned grace", err)
	}
}

func TestSameGroupCrossOSMutualExclusionAndLegacyFiltering(t *testing.T) {
	ctx := context.Background()
	srv, _, sessStore := newTestSessionServer()

	// Desktop family: Windows -> kicked by macOS -> kicked by Linux -> kicked by legacy client explicitly tagged desktop.
	winLogin, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account: "10000", Password: "123456", DeviceID: "dev_win", DeviceName: "WinBox", Platform: "windows",
	})
	if err != nil {
		t.Fatalf("windows login failed: %v", err)
	}
	macLogin, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account: "10000", Password: "123456", DeviceID: "dev_mac", DeviceName: "MacBook", Platform: "macos",
	})
	if err != nil {
		t.Fatalf("macos login failed: %v", err)
	}
	if _, err := srv.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: winLogin.AccessToken}); err == nil {
		t.Fatalf("expected windows session kicked when macos logged in")
	}
	linuxLogin, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account: "10000", Password: "123456", DeviceID: "dev_linux", DeviceName: "UbuntuBox", Platform: "linux",
	})
	if err != nil {
		t.Fatalf("linux login failed: %v", err)
	}
	if _, err := srv.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: macLogin.AccessToken}); err == nil {
		t.Fatalf("expected macos session kicked when linux logged in")
	}

	// Mobile family: Android -> kicked by iOS -> kicked by HarmonyOS; Desktop (Linux) stays active.
	andLogin, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account: "10000", Password: "123456", DeviceID: "dev_and", DeviceName: "AndroidPhone", Platform: "android",
	})
	if err != nil {
		t.Fatalf("android login failed: %v", err)
	}
	iosLogin, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account: "10000", Password: "123456", DeviceID: "dev_ios", DeviceName: "iPhone", Platform: "ios",
	})
	if err != nil {
		t.Fatalf("ios login failed: %v", err)
	}
	if _, err := srv.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: andLogin.AccessToken}); err == nil {
		t.Fatalf("expected android session kicked when ios logged in")
	}
	ohosLogin, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account: "10000", Password: "123456", DeviceID: "dev_ohos", DeviceName: "MatePad", Platform: "harmonyos",
	})
	if err != nil {
		t.Fatalf("harmonyos login failed: %v", err)
	}
	if _, err := srv.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: iosLogin.AccessToken}); err == nil {
		t.Fatalf("expected ios session kicked when harmonyos logged in")
	}
	if _, err := srv.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: linuxLogin.AccessToken}); err != nil {
		t.Fatalf("expected linux desktop session to coexist with harmonyos mobile, got %v", err)
	}

	// Explicit platform without deviceID still enforces desktop mutual exclusion.
	winNoDev, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account: "10000", Password: "123456", DeviceName: "LegacyWin", Platform: "windows",
	})
	if err != nil {
		t.Fatalf("windows login without deviceID failed: %v", err)
	}
	if _, err := srv.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: linuxLogin.AccessToken}); err == nil {
		t.Fatalf("expected linux session kicked by windows login without deviceID")
	}
	// That legacy_single_token windows login is offline relative to ohosLogin, so listing as ohos filters it out,
	// while ohos itself sees only 1 device (itself, online=true).
	listedOhos, err := srv.ListUserSessions(ctx, &sessionrpc.ListUserSessionsReq{
		UserID: "10000", CurrentSessionID: ohosLogin.SessionID,
	})
	if err != nil {
		t.Fatalf("ListUserSessions failed: %v", err)
	}
	if len(listedOhos.Sessions) != 1 || listedOhos.Sessions[0].SessionID != ohosLogin.SessionID || !listedOhos.Sessions[0].Online || !listedOhos.Sessions[0].IsCurrent {
		t.Fatalf("expected only current harmonyos session when legacy desktop token is offline, got %+v", listedOhos.Sessions)
	}
	_ = winNoDev

	// Now replace with a regular windows device + an offline true legacy token; listing from windows sees both desktop & harmonyos,
	// with current marked online=true and offline legacy hidden.
	_, err = srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account: "10000", Password: "123456", Platform: "", // legacy group
	})
	if err != nil {
		t.Fatalf("legacy login failed: %v", err)
	}
	winNamed, err := srv.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account: "10000", Password: "123456", DeviceID: "dev_win_named", DeviceName: "DesktopMain", Platform: "windows",
	})
	if err != nil {
		t.Fatalf("named windows login failed: %v", err)
	}
	listedWin, err := srv.ListUserSessions(ctx, &sessionrpc.ListUserSessionsReq{
		UserID: "10000", CurrentSessionID: winNamed.SessionID,
	})
	if err != nil {
		t.Fatalf("ListUserSessions failed: %v", err)
	}
	if len(listedWin.Sessions) != 2 {
		t.Fatalf("expected 2 non-legacy sessions (winNamed + ohos), got %+v", listedWin.Sessions)
	}
	if listedWin.Sessions[0].SessionID != winNamed.SessionID || !listedWin.Sessions[0].IsCurrent || !listedWin.Sessions[0].Online {
		t.Fatalf("expected current windows session first & online, got %+v", listedWin.Sessions[0])
	}
	if listedWin.Sessions[1].SessionID != ohosLogin.SessionID || listedWin.Sessions[1].IsCurrent || listedWin.Sessions[1].Online {
		t.Fatalf("expected remote harmonyos session offline without WS conn, got %+v", listedWin.Sessions[1])
	}

	// Verify sessionsToDTOsWithOnline marks live WS legacy sessions visible & sorts IsCurrent -> Online -> LastActiveAtMs.
	sessStore.mu.Lock()
	var activeList []*model.UserSession
	for _, s := range sessStore.sessions {
		if s.UserID == "10000" && s.Status == model.SessionStatusActive {
			activeList = append(activeList, s)
		}
	}
	sessStore.mu.Unlock()
	dtos := sessionsToDTOsWithOnline(activeList, winNamed.SessionID, map[string]struct{}{ohosLogin.SessionID: {}}, "")
	if len(dtos) != 2 || !dtos[0].IsCurrent || !dtos[1].Online || dtos[1].SessionID != ohosLogin.SessionID {
		t.Fatalf("unexpected online DTO mapping: %+v", dtos)
	}
}
