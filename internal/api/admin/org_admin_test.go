package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/openimsdk/openmeeting-server/pkg/common/xlsx/definition"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/openimsdk/openmeeting-server/pkg/common/securetools"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/database"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/common/token"
	"github.com/openimsdk/tools/errs"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

type testOrgJournal struct{ p *orgWritePlan }

func (j *testOrgJournal) Pending(context.Context) (*orgWritePlan, error) { return j.p, nil }
func (j *testOrgJournal) Save(_ context.Context, p *orgWritePlan) error {
	if j.p != nil {
		return fmt.Errorf("pending write")
	}
	j.p = p
	return nil
}
func (j *testOrgJournal) Finish(context.Context, string) error { j.p = nil; return nil }

type stubUserController struct {
	users           map[string]*model.User
	storedUserToken map[string]string
}

func (s *stubUserController) FindWithError(_ context.Context, userIDs []string) ([]*model.User, error) {
	return s.FindByUserIDs(context.Background(), userIDs)
}
func (s *stubUserController) Create(_ context.Context, users []*model.User) error {
	for _, u := range users {
		s.users[u.UserID] = u
	}
	return nil
}
func (s *stubUserController) GetByAccount(_ context.Context, account string) (*model.User, error) {
	for _, u := range s.users {
		if u.Account == account {
			return u, nil
		}
	}
	return nil, errs.ErrRecordNotFound.WrapMsg("not found")
}
func (s *stubUserController) GenerateUserID(_ context.Context) (string, error) {
	return "u_gen_1", nil
}
func (s *stubUserController) TakeByExactIdentifier(_ context.Context, identifier string) (*model.User, error) {
	return s.GetByAccount(context.Background(), identifier)
}
func (s *stubUserController) FindByUserIDs(_ context.Context, userIDs []string) ([]*model.User, error) {
	var out []*model.User
	for _, id := range userIDs {
		if u, ok := s.users[id]; ok {
			out = append(out, u)
		}
	}
	return out, nil
}
func (s *stubUserController) UpdateProfile(_ context.Context, userID string, _ string, update map[string]any) error {
	u, ok := s.users[userID]
	if !ok {
		return errs.ErrRecordNotFound
	}
	if v, ok := update["primary_dept_ids"].([]string); ok {
		u.PrimaryDeptIDs = v
	}
	if v, ok := update["employee_no"].(string); ok {
		u.EmployeeNo = v
	}
	if v, ok := update["job_title"].(string); ok {
		u.JobTitle = v
	}
	if v, ok := update["search_tokens"].([]string); ok {
		u.SearchTokens = v
	}
	return nil
}
func (s *stubUserController) UpsertByAccount(_ context.Context, user *model.User) error {
	s.users[user.UserID] = user
	return nil
}
func (s *stubUserController) SearchByPrefix(_ context.Context, _ string, _ string, _ []string, _, _ int64) ([]*model.User, int64, error) {
	return s.ListAll(context.Background(), "", 0, 100)
}
func (s *stubUserController) ListAll(_ context.Context, _ string, offset, limit int64) ([]*model.User, int64, error) {
	var out []*model.User
	for _, u := range s.users {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Account < out[j].Account })
	total := int64(len(out))
	if offset >= total {
		return nil, total, nil
	}
	return out[offset:min(offset+limit, total)], total, nil
}
func (s *stubUserController) IncrementAuthEpoch(_ context.Context, userID string, _ string) (int64, error) {
	u, ok := s.users[userID]
	if !ok {
		return 0, errs.ErrRecordNotFound
	}
	u.AuthEpoch++
	return u.AuthEpoch, nil
}
func (s *stubUserController) UpdateStatusAndBumpEpoch(_ context.Context, userID string, _ string, status int32) (int64, error) {
	u, ok := s.users[userID]
	if !ok {
		return 0, errs.ErrRecordNotFound
	}
	u.Status = status
	u.AuthEpoch++
	return u.AuthEpoch, nil
}

type stubContactDB struct {
	orgTreeMemberCounts           bool
	crossDepartmentProfileDetails *bool
	depts                         []*model.OrgDepartment
	members                       []*model.UserDepartmentMember
	empRecords                    []*model.OrgEmployeeRecord
	version                       int64
	orgCode                       string
	memberVisibility              string
	deptSeq                       int64
	empSeq                        int64
	bumpCalls                     int
	replaceCalls                  int
}

func (s *stubContactDB) ListDepartments(_ context.Context) ([]*model.OrgDepartment, int64, error) {
	return s.depts, s.version, nil
}
func (s *stubContactDB) GetDepartment(_ context.Context, deptID string) (*model.OrgDepartment, error) {
	for _, d := range s.depts {
		if d.DeptID == deptID {
			return d, nil
		}
	}
	return nil, errs.ErrRecordNotFound
}
func (s *stubContactDB) UpsertDepartment(_ context.Context, dept *model.OrgDepartment) error {
	for i, d := range s.depts {
		if d.DeptID == dept.DeptID {
			s.depts[i] = dept
			return nil
		}
	}
	s.depts = append(s.depts, dept)
	return nil
}
func (s *stubContactDB) EnsureDepartmentPath(ctx context.Context, slashPath string) ([]*model.OrgDepartment, error) {
	rawSegments := strings.Split(strings.TrimSpace(slashPath), "/")
	var segments []string
	for _, seg := range rawSegments {
		if trimmed := strings.TrimSpace(seg); trimmed != "" {
			segments = append(segments, trimmed)
		}
	}
	if len(segments) == 0 {
		return nil, nil
	}
	if _, err := s.EnsureOrgCode(ctx); err != nil {
		return nil, err
	}
	parentID := ""
	ancestorPath := "/"
	out := make([]*model.OrgDepartment, 0, len(segments))
	for _, name := range segments {
		var existing *model.OrgDepartment
		for _, d := range s.depts {
			if d.ParentID == parentID && d.Name == name {
				existing = d
				break
			}
		}
		if existing != nil {
			out = append(out, existing)
			parentID = existing.DeptID
			ancestorPath = ancestorPath + existing.DeptID + "/"
			continue
		}
		code, err := s.AllocateDeptCode(ctx)
		if err != nil {
			return nil, err
		}
		deptID := fmt.Sprintf("dept_%s_%s", code, name)
		dept := &model.OrgDepartment{
			DeptID:       deptID,
			DeptCode:     code,
			ParentID:     parentID,
			Name:         name,
			AncestorPath: ancestorPath,
			Version:      s.version + 1,
			UpdatedAt:    1,
		}
		if err := s.UpsertDepartment(ctx, dept); err != nil {
			return nil, err
		}
		out = append(out, dept)
		parentID = deptID
		ancestorPath = ancestorPath + deptID + "/"
	}
	return out, nil
}
func (s *stubContactDB) SetUserDepartments(_ context.Context, _ string, _ []string, _ bool) error {
	return nil
}
func (s *stubContactDB) ListDepartmentMembers(_ context.Context, deptID string, _, _ int64) ([]*model.UserDepartmentMember, int64, error) {
	var out []*model.UserDepartmentMember
	for _, m := range s.members {
		if m.DeptID == deptID {
			out = append(out, m)
		}
	}
	return out, int64(len(out)), nil
}
func (s *stubContactDB) ListAllDepartmentMembers(_ context.Context) ([]*model.UserDepartmentMember, error) {
	return s.members, nil
}
func (s *stubContactDB) ListUserDepartments(_ context.Context, userID string) ([]*model.UserDepartmentMember, error) {
	var out []*model.UserDepartmentMember
	for _, m := range s.members {
		if m.UserID == userID {
			out = append(out, m)
		}
	}
	return out, nil
}
func (s *stubContactDB) ListUsersDepartments(_ context.Context, userIDs []string) (map[string][]*model.UserDepartmentMember, error) {
	set := make(map[string]struct{}, len(userIDs))
	for _, id := range userIDs {
		set[id] = struct{}{}
	}
	out := make(map[string][]*model.UserDepartmentMember, len(userIDs))
	for _, m := range s.members {
		if _, ok := set[m.UserID]; ok {
			out[m.UserID] = append(out[m.UserID], m)
		}
	}
	return out, nil
}
func (s *stubContactDB) ReplaceOrgSnapshot(_ context.Context, depts []*model.OrgDepartment, members []*model.UserDepartmentMember, minVersion int64) (int64, error) {
	s.replaceCalls++
	if s.version == minVersion {
		return minVersion, nil
	}
	if s.version > minVersion {
		return 0, fmt.Errorf("replace org snapshot: %w", database.ErrOrgWriteSuperseded)
	}
	for _, d := range depts {
		d.Version = minVersion
		d.UpdatedAt = minVersion
	}
	s.depts = depts
	s.members = members
	s.version = minVersion
	return minVersion, nil
}
func (s *stubContactDB) BumpOrgTreeVersion(_ context.Context, minVersion int64) (int64, error) {
	s.bumpCalls++
	if minVersion > s.version {
		s.version = minVersion
	} else {
		s.version++
	}
	return s.version, nil
}
func (s *stubContactDB) GetOrgTreeMemberCounts(_ context.Context) (bool, error) {
	return s.orgTreeMemberCounts, nil
}
func (s *stubContactDB) SetOrgTreeMemberCounts(_ context.Context, show bool) error {
	s.orgTreeMemberCounts = show
	return nil
}
func (s *stubContactDB) GetCrossDepartmentProfileDetails(_ context.Context) (bool, error) {
	return s.crossDepartmentProfileDetails == nil || *s.crossDepartmentProfileDetails, nil
}
func (s *stubContactDB) SetCrossDepartmentProfileDetails(_ context.Context, show bool) error {
	s.crossDepartmentProfileDetails = &show
	return nil
}
func (s *stubContactDB) GetOrgMemberVisibility(_ context.Context) (string, error) {
	return model.NormalizeOrgMemberVisibility(s.memberVisibility), nil
}
func (s *stubContactDB) SetOrgMemberVisibility(_ context.Context, visibility string) error {
	s.memberVisibility = model.NormalizeOrgMemberVisibility(visibility)
	return nil
}
func (s *stubContactDB) GetOrgCode(context.Context) (string, error) { return s.orgCode, nil }
func (s *stubContactDB) EnsureOrgCode(_ context.Context) (string, error) {
	if s.orgCode == "" {
		s.orgCode = "O00001"
	}
	return s.orgCode, nil
}
func (s *stubContactDB) AllocateDeptCode(_ context.Context) (string, error) {
	s.deptSeq++
	return fmt.Sprintf("D%05d", s.deptSeq), nil
}
func (s *stubContactDB) AllocateEmployeeNo(_ context.Context) (string, error) {
	s.empSeq++
	return fmt.Sprintf("E%05d", s.empSeq), nil
}
func (s *stubContactDB) CreateEmployeeRecord(_ context.Context, rec *model.OrgEmployeeRecord) error {
	for _, old := range s.empRecords {
		if rec.RecordID != "" && rec.RecordID == old.RecordID {
			return nil
		}
	}
	if rec.RecordID == "" {
		rec.RecordID = fmt.Sprintf("rec_%d", len(s.empRecords)+1)
	}
	cp := *rec
	s.empRecords = append(s.empRecords, &cp)
	return nil
}
func (s *stubContactDB) UpdateActiveEmployeeRecord(_ context.Context, userID, nickname, jobTitle string, deptNames []string) error {
	for _, rec := range s.empRecords {
		if rec.UserID == userID && rec.Status == model.OrgEmployeeStatusActive {
			if nickname != "" {
				rec.Nickname = nickname
			}
			rec.JobTitle = jobTitle
			rec.DeptNames = append([]string(nil), deptNames...)
		}
	}
	return nil
}
func (s *stubContactDB) MarkEmployeeRecordRemoved(_ context.Context, userID string, removedAt int64, reason, removedByUserID, removedByAccount string, lastDeptNames []string) (int64, error) {
	var count int64
	for _, rec := range s.empRecords {
		if rec.UserID == userID && rec.Status == model.OrgEmployeeStatusActive {
			rec.Status = model.OrgEmployeeStatusRemoved
			rec.RemovedAt = removedAt
			rec.RemovedReason = reason
			rec.RemovedByUserID = removedByUserID
			rec.RemovedByAccount = removedByAccount
			if len(lastDeptNames) > 0 {
				rec.DeptNames = append([]string(nil), lastDeptNames...)
			}
			count++
		}
	}
	return count, nil
}
func (s *stubContactDB) ListUserEmployeeRecords(_ context.Context, userID string) ([]*model.OrgEmployeeRecord, error) {
	var out []*model.OrgEmployeeRecord
	for i := len(s.empRecords) - 1; i >= 0; i-- {
		if s.empRecords[i].UserID == userID {
			out = append(out, s.empRecords[i])
		}
	}
	return out, nil
}
func (s *stubContactDB) ListAllEmployeeRecords(_ context.Context) ([]*model.OrgEmployeeRecord, error) {
	out := make([]*model.OrgEmployeeRecord, 0, len(s.empRecords))
	for i := len(s.empRecords) - 1; i >= 0; i-- {
		out = append(out, s.empRecords[i])
	}
	return out, nil
}
func (s *stubContactDB) ListRelations(_ context.Context, _ string, _ int64) ([]*model.ContactRelation, error) {
	return nil, nil
}
func (s *stubContactDB) GetRelation(_ context.Context, _, _ string) (*model.ContactRelation, error) {
	return nil, errs.ErrRecordNotFound
}
func (s *stubContactDB) UpsertRelation(_ context.Context, _ *model.ContactRelation) error { return nil }
func (s *stubContactDB) EnsurePersonalContact(_ context.Context, _ string, _ string) (*model.ContactRelation, error) {
	return nil, nil
}
func (s *stubContactDB) RemoveRelation(_ context.Context, _, _ string) error    { return nil }
func (s *stubContactDB) IsBlocked(_ context.Context, _, _ string) (bool, error) { return false, nil }
func (s *stubContactDB) ListGroups(_ context.Context, _ string) ([]*model.ContactGroup, error) {
	return nil, nil
}
func (s *stubContactDB) UpsertGroup(_ context.Context, _ *model.ContactGroup) error { return nil }
func (s *stubContactDB) DeleteGroup(_ context.Context, _, _ string) error           { return nil }
func (s *stubContactDB) CreateRequest(_ context.Context, _ *model.ContactRequest) error {
	return nil
}
func (s *stubContactDB) GetRequest(_ context.Context, _ string) (*model.ContactRequest, error) {
	return nil, errs.ErrRecordNotFound
}
func (s *stubContactDB) FindPendingRequest(_ context.Context, _, _ string) (*model.ContactRequest, error) {
	return nil, nil
}
func (s *stubContactDB) UpdateRequestStatus(_ context.Context, _ string, _, _ int32, _ int64) (bool, error) {
	return false, nil
}
func (s *stubContactDB) ListRequests(_ context.Context, _ string, _ int64) ([]*model.ContactRequest, error) {
	return nil, nil
}

func makeSeededUser(id, account, nickname, rawPass string) *model.User {
	hash, hashErr := securetools.HashPassword(rawPass)
	if hashErr != nil {
		panic(hashErr)
	}
	salt := ""
	return &model.User{
		UserID:    id,
		Account:   account,
		Nickname:  nickname,
		Password:  hash,
		SaltValue: salt,
	}
}

type settingsOnlyContact struct {
	*stubContactDB
	readFullOrg bool
}

func (s *settingsOnlyContact) ListAllDepartmentMembers(ctx context.Context) ([]*model.UserDepartmentMember, error) {
	s.readFullOrg = true
	return s.stubContactDB.ListAllDepartmentMembers(ctx)
}

func (s *settingsOnlyContact) ListAllEmployeeRecords(ctx context.Context) ([]*model.OrgEmployeeRecord, error) {
	s.readFullOrg = true
	return s.stubContactDB.ListAllEmployeeRecords(ctx)
}

func TestCompactOrgSettingsCommit(t *testing.T) {
	founder := makeSeededUser("founder", "founder", "Founder", "password")
	users := &stubUserController{users: map[string]*model.User{founder.UserID: founder}}
	contacts := &settingsOnlyContact{stubContactDB: &stubContactDB{version: 5}}
	tokens := token.New(1, "admin-test-secret")
	api := NewAdminApi(users, contacts, nil, nil, tokens, []string{founder.Account}, &testOrgJournal{})
	router := gin.New()
	registerAdminRoutes(router, api)
	jwt, _, err := tokens.CreateAccessToken(token.AccessClaims{UserID: founder.UserID}, tokens.Expires)
	if err != nil {
		t.Fatal(err)
	}
	commit := func(payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/admin/org/commit", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("token", jwt)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	first := commit(`{"expectedVersion":5,"orgTreeMemberCounts":true}`)
	var response struct {
		ErrCode int                        `json:"errCode"`
		Data    map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &response); err != nil || first.Code != http.StatusOK || response.ErrCode != 0 {
		t.Fatalf("compact commit HTTP %d: %s", first.Code, first.Body)
	}
	if _, present := response.Data["employeeRecords"]; present || contacts.readFullOrg {
		t.Fatalf("settings commit read or returned a full organization: %s", first.Body)
	}
	if !contacts.orgTreeMemberCounts || contacts.version <= 5 {
		t.Fatalf("settings or version were not saved, version=%d", contacts.version)
	}
	stale := commit(`{"expectedVersion":5,"orgTreeMemberCounts":false}`)
	if stale.Code != http.StatusConflict || !contacts.orgTreeMemberCounts {
		t.Fatalf("stale commit HTTP %d, settings=%t", stale.Code, contacts.orgTreeMemberCounts)
	}
}

type failProfileWrite struct {
	*stubUserController
	fail bool
}

func (s *failProfileWrite) UpdateProfile(ctx context.Context, id, account string, fields map[string]any) error {
	if s.fail {
		s.fail = false
		return fmt.Errorf("profile unavailable")
	}
	return s.stubUserController.UpdateProfile(ctx, id, account, fields)
}
func TestOrgWriteResumesAfterProfileFailure(t *testing.T) {
	founder := makeSeededUser("founder", "owner", "Owner", "password")
	users := &failProfileWrite{&stubUserController{users: map[string]*model.User{"founder": founder}}, true}
	db := &stubContactDB{version: 5}
	journal := &testOrgJournal{}
	tokens := token.New(1, "test-secret")
	jwt, _, err := tokens.CreateAccessToken(token.AccessClaims{UserID: founder.UserID}, tokens.Expires)
	if err != nil {
		t.Fatal(err)
	}
	commit := func() *httptest.ResponseRecorder {
		// New API instance with the same persisted state simulates a restart.
		api := NewAdminApi(users, db, nil, nil, tokens, []string{"owner"}, journal)
		router := gin.New()
		registerAdminRoutes(router, api)
		req := httptest.NewRequest(http.MethodPost, "/admin/org/commit", strings.NewReader(`{"expectedVersion":5,"departments":[{"deptID":"tmp_d","name":"team"}],"members":[{"deptID":"tmp_d","userID":"founder"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("token", jwt)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	first := commit()
	if journal.p == nil || db.version != 5 || len(db.empRecords) != 1 || founder.EmployeeNo != "" {
		t.Fatalf("unrecoverable first write: %s", first.Body)
	}
	planned, err := json.Marshal(journal.p)
	if err != nil {
		t.Fatal(err)
	}
	journal.p = new(orgWritePlan)
	if err := json.Unmarshal(planned, journal.p); err != nil {
		t.Fatal(err)
	}
	second := commit()
	if journal.p != nil || len(db.empRecords) != 1 || founder.EmployeeNo != db.empRecords[0].EmployeeNo || len(founder.PrimaryDeptIDs) != 1 ||
		len(db.members) != 1 || db.members[0].DeptID != founder.PrimaryDeptIDs[0] || db.version <= 5 {
		t.Fatalf("retry failed: %s", second.Body)
	}
}

func TestOrgWriteCodecRoundTrip(t *testing.T) {
	vis := model.OrgMemberVisibilityOwnDept
	workDetails := false
	treeCounts := true
	title := "Principal"
	depts := []string{"d1"}
	tokens := []string{"tok1", "tok2"}
	plan := &orgWritePlan{
		RequestKey:  "req_abc",
		Version:     42,
		Visibility:  &vis,
		WorkDetails: &workDetails,
		TreeCounts:  &treeCounts,
		Replace:     true,
		Departments: []*model.OrgDepartment{{DeptID: "d1", DeptCode: "D00001", Name: "Eng", AncestorPath: "/"}},
		Members:     []*model.UserDepartmentMember{{DeptID: "d1", UserID: "u1", IsLeader: true}},
		Remap:       map[string]string{"tmp_1": "d1"},
		Users: []orgUserWrite{
			{
				UserID: "u1", Account: "a1", Nickname: "Alice", EmployeeNo: "E00001",
				Title: &title, Departments: &depts, Tokens: &tokens,
				Create:  &model.OrgEmployeeRecord{RecordID: "r1", OrgCode: "O00001", EmployeeNo: "E00001", UserID: "u1", Status: model.OrgEmployeeStatusActive},
				Remove:  &model.OrgEmployeeRecord{UserID: "u1", RemovedAt: 100, RemovedReason: "left", DeptNames: []string{"Old"}},
				Refresh: &orgEmployeeUpdate{Title: "Principal", Departments: []string{"Eng"}},
			},
		},
	}
	raw, err := encodeOrgWritePlan(plan)
	if err != nil {
		t.Fatalf("encodeOrgWritePlan failed: %v", err)
	}
	decoded, err := decodeOrgWritePlan(raw)
	if err != nil {
		t.Fatalf("decodeOrgWritePlan failed: %v", err)
	}
	if !reflect.DeepEqual(decoded, plan) {
		t.Fatalf("decoded plan mismatch:\ngot:  %+v\nwant: %+v", decoded, plan)
	}
}

func TestOrgWriteSupersededDoesNotBrickRecovery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	founder := makeSeededUser("founder", "owner", "Owner", "password")
	users := &stubUserController{users: map[string]*model.User{"founder": founder}}
	db := &stubContactDB{version: 10}
	vis := model.OrgMemberVisibilityOwnDept
	staleTokens := []string{"stale"}
	journal := &testOrgJournal{
		p: &orgWritePlan{
			RequestKey: "stale_key",
			Version:    5,
			Visibility: &vis,
			Replace:    true,
			Users: []orgUserWrite{
				{UserID: "founder", Account: "owner", EmployeeNo: "E99999", Tokens: &staleTokens},
			},
		},
	}
	tokens := token.New(1, "test-secret")
	api := NewAdminApi(users, db, nil, nil, tokens, []string{"owner"}, journal)

	restored, _, err := api.resumeOrgWrite(context.Background())
	if err != nil {
		t.Fatalf("resumeOrgWrite should discard superseded plan without error, got: %v", err)
	}
	if restored != nil || journal.p != nil {
		t.Fatalf("superseded journal should be cleared: restored=%+v journal=%+v", restored, journal.p)
	}
	if founder.EmployeeNo != "" || db.memberVisibility != "" {
		t.Fatalf("superseded plan mutated state: empNo=%q vis=%q", founder.EmployeeNo, db.memberVisibility)
	}

	jwt, _, err := tokens.CreateAccessToken(token.AccessClaims{UserID: founder.UserID}, tokens.Expires)
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	registerAdminRoutes(router, api)
	req := httptest.NewRequest(http.MethodPost, "/admin/org/commit", strings.NewReader(`{"expectedVersion":10,"departments":[{"deptID":"tmp_d","name":"team"}],"members":[{"deptID":"tmp_d","userID":"founder"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("token", jwt)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || db.version <= 10 || founder.EmployeeNo == "" {
		t.Fatalf("subsequent commit failed after superseded recovery: HTTP %d %s", rec.Code, rec.Body)
	}
}

func TestOrgWriteCompletedBeforeJournalFinishDoesNotOverwriteUser(t *testing.T) {
	founder := makeSeededUser("founder", "owner", "NewName", "password")
	founder.SearchTokens = []string{"new-tok"}
	users := &stubUserController{users: map[string]*model.User{"founder": founder}}
	db := &stubContactDB{version: 6}
	oldTokens := []string{"old-tok"}
	journal := &testOrgJournal{
		p: &orgWritePlan{
			RequestKey: "k6",
			Version:    6,
			Users: []orgUserWrite{
				{UserID: "founder", Account: "owner", Nickname: "OldName", EmployeeNo: "E00001", Tokens: &oldTokens},
			},
		},
	}
	api := NewAdminApi(users, db, nil, nil, token.New(1, "test-secret"), []string{"owner"}, journal)
	restored, version, err := api.resumeOrgWrite(context.Background())
	if err != nil || restored == nil || version != 6 || journal.p != nil {
		t.Fatalf("expected clean finish for already-committed plan: restored=%+v ver=%d err=%v journal=%+v", restored, version, err, journal.p)
	}
	if founder.Nickname != "NewName" || !reflect.DeepEqual(founder.SearchTokens, []string{"new-tok"}) || founder.EmployeeNo != "" {
		t.Fatalf("resume overwrote newer user fields: nick=%q tokens=%v empNo=%q", founder.Nickname, founder.SearchTokens, founder.EmployeeNo)
	}
}

func TestOrgPagesReadRecoversPendingWrite(t *testing.T) {
	gin.SetMode(gin.TestMode)
	founder := makeSeededUser("founder", "owner", "Owner", "password")
	users := &failProfileWrite{&stubUserController{users: map[string]*model.User{"founder": founder}}, true}
	db := &stubContactDB{version: 5}
	journal := &testOrgJournal{}
	tokens := token.New(1, "test-secret")
	jwt, _, err := tokens.CreateAccessToken(token.AccessClaims{UserID: founder.UserID}, tokens.Expires)
	if err != nil {
		t.Fatal(err)
	}
	api := NewAdminApi(users, db, nil, nil, tokens, []string{"owner"}, journal)
	router := gin.New()
	registerAdminRoutes(router, api)

	commitReq := httptest.NewRequest(http.MethodPost, "/admin/org/commit", strings.NewReader(`{"expectedVersion":5,"departments":[{"deptID":"tmp_d","name":"team"}],"members":[{"deptID":"tmp_d","userID":"founder"}]}`))
	commitReq.Header.Set("Content-Type", "application/json")
	commitReq.Header.Set("token", jwt)
	commitRec := httptest.NewRecorder()
	router.ServeHTTP(commitRec, commitReq)
	if journal.p == nil || db.version != 5 || len(db.empRecords) != 1 {
		t.Fatalf("expected pending journal after injected failure: HTTP %d %s", commitRec.Code, commitRec.Body)
	}

	readReq := httptest.NewRequest(http.MethodGet, "/admin/org/memberships", nil)
	readReq.Header.Set("token", jwt)
	readRec := httptest.NewRecorder()
	router.ServeHTTP(readRec, readReq)
	if readRec.Code != http.StatusOK {
		t.Fatalf("memberships read failed: HTTP %d %s", readRec.Code, readRec.Body)
	}
	var resp struct {
		ErrCode int `json:"errCode"`
		Data    struct {
			TreeVersion int64              `json:"treeVersion"`
			Members     []orgMemberPayload `json:"members"`
		} `json:"data"`
	}
	if err := json.Unmarshal(readRec.Body.Bytes(), &resp); err != nil || resp.ErrCode != 0 {
		t.Fatalf("bad memberships response: %v %s", err, readRec.Body)
	}
	if journal.p != nil || len(resp.Data.Members) != 1 || resp.Data.Members[0].UserID != "founder" ||
		resp.Data.TreeVersion <= 5 || founder.EmployeeNo == "" || len(db.empRecords) != 1 {
		t.Fatalf("paginated read did not recover pending write cleanly: resp=%+v empNo=%q recs=%d journal=%+v",
			resp, founder.EmployeeNo, len(db.empRecords), journal.p)
	}
}

func TestFounderAuthAndOrgApply(t *testing.T) {
	gin.SetMode(gin.TestMode)

	founder := makeSeededUser("u-founder", "10000", "Founder", "pass123")
	normal := makeSeededUser("u-normal", "10001", "Normal", "pass123")
	normal.Email = "normal@example.com"
	normal.Signature = "hello world"

	userCtrl := &stubUserController{
		users: map[string]*model.User{
			founder.UserID: founder,
			normal.UserID:  normal,
		},
		storedUserToken: map[string]string{
			founder.UserID: "desktop-client-jwt-must-remain-untouched",
		},
	}
	for i := 0; i < 10000; i++ {
		id := fmt.Sprintf("filler-%05d", i)
		userCtrl.users[id] = &model.User{UserID: id, Account: fmt.Sprintf("0%05d", i)}
	}
	contactDB := &stubContactDB{}
	tok := token.New(1, "admin-test-secret")
	apiAdmin := NewAdminApi(userCtrl, contactDB, nil, nil, tok, []string{"10000"}, &testOrgJournal{})

	r := gin.New()
	r.Use(gin.Recovery(), adminCorsHandler)
	registerAdminRoutes(r, apiAdmin)

	// 1. Embedded Web UI is served without auth or operationID
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/", "text/html"},
		{"/admin/ui/app.js", "application/javascript"},
		{"/admin/ui/locale.js", "application/javascript"},
		{"/admin/ui/app.css", "text/css"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d want 200", tc.path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !bytes.Contains([]byte(ct), []byte(tc.want)) {
			t.Fatalf("GET %s content-type=%q want substring %q", tc.path, ct, tc.want)
		}
	}

	// 2. Non-founder login must be rejected
	{
		body := bytes.NewBufferString(`{"account":"10001","password":"pass123"}`)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/login", body)
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(rec, req)
		var resp struct {
			ErrCode int `json:"errCode"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if resp.ErrCode == 0 {
			t.Fatalf("expected non-founder login to fail, got body=%s", rec.Body.String())
		}
	}

	// 3. Founder login succeeds and does NOT overwrite desktop client token
	var adminJWT string
	{
		body := bytes.NewBufferString(`{"account":"10000","password":"pass123"}`)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/login", body)
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(rec, req)
		var resp struct {
			ErrCode int `json:"errCode"`
			Data    struct {
				AdminToken string `json:"adminToken"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.ErrCode != 0 || resp.Data.AdminToken == "" {
			t.Fatalf("founder login failed: %s", rec.Body.String())
		}
		adminJWT = resp.Data.AdminToken
		if userCtrl.storedUserToken[founder.UserID] != "desktop-client-jwt-must-remain-untouched" {
			t.Fatalf("admin login unexpectedly modified desktop client token!")
		}
	}

	for _, disabled := range []bool{true, false} {
		if disabled {
			founder.Status = model.UserStatusDisabled
		} else {
			founder.Status = model.UserStatusActive
			founder.AuthEpoch++
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/admin/org/snapshot", nil)
		req.Header.Set("token", adminJWT)
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("invalid founder session accepted: %d", rec.Code)
		}
	}
	founder.AuthEpoch--
	// 4. Unauthenticated snapshot request rejected with 401
	{
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/admin/org/snapshot", nil)
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for unauthenticated snapshot, got %d", rec.Code)
		}
	}

	// 5. Apply multi-level org snapshot: auto-assigns O00001, D00001/D00002, E00001; ignores any forged employeeNo override.
	var dept1ID, dept2ID string
	{
		payload := `{
			"departments": [
				{"deptID": "tmp_1", "parentID": "", "name": "总部", "sortOrder": 1},
				{"deptID": "tmp_2", "parentID": "tmp_1", "name": "研发部", "sortOrder": 2}
			],
			"members": [
				{"deptID": "tmp_2", "userID": "u-normal", "isLeader": true, "sortOrder": 0}
			],
			"userUpdates": [
				{"userID": "u-normal", "employeeNo": "FORGED999", "jobTitle": "架构师"}
			]
		}`
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/org/apply", bytes.NewBufferString(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("token", adminJWT)
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("apply failed HTTP %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			ErrCode int `json:"errCode"`
			Data    struct {
				OrgCode         string                     `json:"orgCode"`
				TreeVersion     int64                      `json:"treeVersion"`
				Departments     []orgDeptPayload           `json:"departments"`
				EmployeeRecords []orgEmployeeRecordPayload `json:"employeeRecords"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.ErrCode != 0 {
			t.Fatalf("apply resp error: %s", rec.Body.String())
		}
		if resp.Data.OrgCode != "O00001" {
			t.Fatalf("expected orgCode O00001, got %q", resp.Data.OrgCode)
		}
		if len(resp.Data.Departments) != 2 || resp.Data.TreeVersion <= 0 {
			t.Fatalf("unexpected applied snapshot: %+v", resp.Data)
		}
		if resp.Data.Departments[0].DeptCode != "D00001" || resp.Data.Departments[1].DeptCode != "D00002" {
			t.Fatalf("expected dept codes D00001/D00002, got %+v", resp.Data.Departments)
		}
		dept1ID = resp.Data.Departments[0].DeptID
		dept2ID = resp.Data.Departments[1].DeptID
		if contactDB.bumpCalls != 0 || contactDB.replaceCalls != 1 || resp.Data.TreeVersion != contactDB.version {
			t.Fatalf("expected single version bump inside ReplaceOrgSnapshot, bumpCalls=%d replaceCalls=%d respVer=%d dbVer=%d",
				contactDB.bumpCalls, contactDB.replaceCalls, resp.Data.TreeVersion, contactDB.version)
		}
		if normal.EmployeeNo != "E00001" {
			t.Fatalf("expected auto-assigned immutable employeeNo E00001, got %q", normal.EmployeeNo)
		}
		if len(normal.PrimaryDeptIDs) != 1 || normal.JobTitle != "架构师" {
			t.Fatalf("expected normal user primary_dept_ids & jobTitle updated, got depts=%v title=%q", normal.PrimaryDeptIDs, normal.JobTitle)
		}
		if len(founder.PrimaryDeptIDs) != 0 || founder.EmployeeNo != "" {
			t.Fatalf("founder not in org should have empty depts & empty employeeNo, got %v %q", founder.PrimaryDeptIDs, founder.EmployeeNo)
		}
	}

	// 6. Cyclic hierarchy must be rejected
	{
		_, _, _, err := normalizeOrgSnapshotInput([]orgDeptPayload{
			{DeptID: "d1", ParentID: "d2", Name: "A"},
			{DeptID: "d2", ParentID: "d1", Name: "B"},
		}, nil, 100)
		if err == nil {
			t.Fatalf("expected cyclic department hierarchy to be rejected")
		}
	}

	// 7. Remove u-normal with optional removal reason, while adding u-founder:
	//    - u-normal keeps E00001 + email + signature, record archived with reason
	//    - u-founder gets E00002 (never reuses E00001)
	{
		payload := fmt.Sprintf(`{
			"departments": [
				{"deptID": %q, "parentID": "", "name": "总部", "sortOrder": 1},
				{"deptID": %q, "parentID": %q, "name": "研发部", "sortOrder": 2}
			],
			"members": [
				{"deptID": %q, "userID": "u-founder", "isLeader": true, "sortOrder": 0}
			],
			"removalReasons": {
				"u-normal": "项目调岗离组"
			}
		}`, dept1ID, dept2ID, dept1ID, dept2ID)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/org/apply", bytes.NewBufferString(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("token", adminJWT)
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("remove+add apply failed: %s", rec.Body.String())
		}
		if normal.EmployeeNo != "E00001" || normal.Email != "normal@example.com" || normal.Signature != "hello world" {
			t.Fatalf("removed user should keep employeeNo & personal profile, got emp=%q email=%q sig=%q",
				normal.EmployeeNo, normal.Email, normal.Signature)
		}
		if len(normal.PrimaryDeptIDs) != 0 {
			t.Fatalf("expected removed user primary_dept_ids empty, got %v", normal.PrimaryDeptIDs)
		}
		if founder.EmployeeNo != "E00002" {
			t.Fatalf("expected founder to receive never-reused E00002, got %q", founder.EmployeeNo)
		}
		recs, _ := contactDB.ListUserEmployeeRecords(context.Background(), "u-normal")
		if len(recs) != 1 || recs[0].Status != model.OrgEmployeeStatusRemoved || recs[0].RemovedReason != "项目调岗离组" || recs[0].EmployeeNo != "E00001" {
			t.Fatalf("unexpected archived record for u-normal: %+v", recs)
		}
	}

	// 8. Re-add u-normal into org: must receive BRAND NEW E00003 (never reusing E00001!),
	//    while E00001 archive record + removal reason remain permanently stored.
	{
		payload := fmt.Sprintf(`{
			"departments": [
				{"deptID": %q, "parentID": "", "name": "总部", "sortOrder": 1},
				{"deptID": %q, "parentID": %q, "name": "研发部", "sortOrder": 2}
			],
			"members": [
				{"deptID": %q, "userID": "u-founder", "isLeader": true, "sortOrder": 0},
				{"deptID": %q, "userID": "u-normal", "isLeader": false, "sortOrder": 1}
			]
		}`, dept1ID, dept2ID, dept1ID, dept2ID, dept2ID)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/org/apply", bytes.NewBufferString(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("token", adminJWT)
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("re-join apply failed: %s", rec.Body.String())
		}
		if normal.EmployeeNo != "E00003" {
			t.Fatalf("expected re-joining user to receive brand new E00003 (never reusing E00001), got %q", normal.EmployeeNo)
		}
		if founder.EmployeeNo != "E00002" {
			t.Fatalf("staying member must keep immutable E00002, got %q", founder.EmployeeNo)
		}
		recs, _ := contactDB.ListUserEmployeeRecords(context.Background(), "u-normal")
		if len(recs) != 2 {
			t.Fatalf("expected 2 records (active E00003 + archived E00001), got %d", len(recs))
		}
		if recs[0].EmployeeNo != "E00003" || recs[0].Status != model.OrgEmployeeStatusActive {
			t.Fatalf("expected newest record active E00003, got %+v", recs[0])
		}
		if recs[1].EmployeeNo != "E00001" || recs[1].Status != model.OrgEmployeeStatusRemoved || recs[1].RemovedReason != "项目调岗离组" {
			t.Fatalf("expected historical archived record E00001 intact, got %+v", recs[1])
		}
	}

	// 9. Founder configures org-wide default visibility (own_dept) AND per-department override (all on dept2)
	{
		payload := fmt.Sprintf(`{
			"memberVisibility": "own_dept",
			"departments": [
				{"deptID": %q, "parentID": "", "name": "总部", "sortOrder": 1, "memberVisibility": ""},
				{"deptID": %q, "parentID": %q, "name": "研发部", "sortOrder": 2, "memberVisibility": "all"}
			],
			"members": [
				{"deptID": %q, "userID": "u-founder", "isLeader": true, "sortOrder": 0},
				{"deptID": %q, "userID": "u-normal", "isLeader": false, "sortOrder": 1}
			]
		}`, dept1ID, dept2ID, dept1ID, dept2ID, dept2ID)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/org/apply", bytes.NewBufferString(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("token", adminJWT)
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("visibility apply failed: %s", rec.Body.String())
		}
		var resp struct {
			ErrCode int `json:"errCode"`
			Data    struct {
				MemberVisibility string           `json:"memberVisibility"`
				Departments      []orgDeptPayload `json:"departments"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.ErrCode != 0 {
			t.Fatalf("visibility resp err: %s", rec.Body.String())
		}
		if resp.Data.MemberVisibility != model.OrgMemberVisibilityOwnDept {
			t.Fatalf("expected org memberVisibility=own_dept, got %q", resp.Data.MemberVisibility)
		}
		if resp.Data.Departments[0].MemberVisibility != "" || resp.Data.Departments[1].MemberVisibility != model.OrgMemberVisibilityAll {
			t.Fatalf("unexpected dept visibility overrides: %+v", resp.Data.Departments)
		}
	}

	t.Run("save organization across all user pages", func(t *testing.T) {
		const memberCount = 10002
		for id, user := range userCtrl.users {
			if id == founder.UserID || id == normal.UserID {
				continue
			}
			user.PrimaryDeptIDs = []string{dept2ID}
			user.EmployeeNo = "E-" + id
			user.SearchTokens = model.BuildSearchTokens(user, "研发部")
			contactDB.members = append(contactDB.members, &model.UserDepartmentMember{DeptID: dept2ID, UserID: id})
			contactDB.empRecords = append(contactDB.empRecords, &model.OrgEmployeeRecord{
				EmployeeNo: user.EmployeeNo, UserID: id, Status: model.OrgEmployeeStatusActive,
			})
		}
		request := func(method, path string, body []byte) []byte {
			t.Helper()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(method, path, bytes.NewReader(body))
			req.Header.Set("token", adminJWT)
			req.Header.Set("Content-Type", "application/json")
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s returned HTTP %d", method, path, rec.Code)
			}
			return rec.Body.Bytes()
		}
		var before struct {
			ErrCode int
			Data    struct {
				applyOrgSnapshotReq
				Users []adminUserPayload
			}
		}
		if err := json.Unmarshal(request(http.MethodGet, "/admin/org/snapshot", nil), &before); err != nil ||
			before.ErrCode != 0 || len(before.Data.Users) != memberCount || len(before.Data.Members) != memberCount {
			t.Fatalf("snapshot lost users or memberships: err=%v code=%d users=%d members=%d",
				err, before.ErrCode, len(before.Data.Users), len(before.Data.Members))
		}
		if before.Data.CrossDepartmentProfileDetails == nil || !*before.Data.CrossDepartmentProfileDetails {
			t.Fatal("cross-department work details should be enabled by default")
		}
		if before.Data.OrgTreeMemberCounts == nil || *before.Data.OrgTreeMemberCounts {
			t.Fatal("child-node counts should be the default")
		}
		show := false
		before.Data.CrossDepartmentProfileDetails = &show
		showCounts := true
		before.Data.OrgTreeMemberCounts = &showCounts
		title := "高级架构师"
		before.Data.UserUpdates = []adminUserUpdateInput{{UserID: normal.UserID, JobTitle: &title}}
		payload, err := json.Marshal(before.Data.applyOrgSnapshotReq)
		if err != nil {
			t.Fatal(err)
		}
		var after struct {
			ErrCode int
			Data    struct {
				OrgTreeMemberCounts bool
				Members             []orgMemberPayload
			}
		}
		if err := json.Unmarshal(request(http.MethodPost, "/admin/org/apply", payload), &after); err != nil ||
			after.ErrCode != 0 || len(after.Data.Members) != memberCount {
			t.Fatalf("full save lost memberships: err=%v code=%d members=%d", err, after.ErrCode, len(after.Data.Members))
		}
		if show, err := contactDB.GetCrossDepartmentProfileDetails(context.Background()); err != nil || show {
			t.Fatalf("cross-department setting not saved: show=%v err=%v", show, err)
		}
		if !after.Data.OrgTreeMemberCounts {
			t.Fatal("member-count display setting was not saved and returned")
		}
		if normal.JobTitle != title || normal.EmployeeNo != "E00003" {
			t.Fatalf("later-page user job title=%q employee number=%q", normal.JobTitle, normal.EmployeeNo)
		}
	})

}

func TestImportKeepsDisabledAccount(t *testing.T) {
	u := makeSeededUser("u", "disabled", "Before", "password")
	u.Status = model.UserStatusDisabled
	users := &stubUserController{users: map[string]*model.User{u.UserID: u}}
	api := NewAdminApi(users, nil, nil, nil, token.New(1, "test"), nil, &testOrgJournal{})
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	if err := api.importUsersWithOrg(c, []definition.User{{Account: "disabled", Nickname: "After"}}); err != nil {
		t.Fatal(err)
	}
	if users.users[u.UserID].Status != model.UserStatusDisabled {
		t.Fatal("import reactivated disabled account")
	}
}

func TestUpsertDepartmentInitializesOrgCodeAndOverviewSnapshot(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("empty_db_upsert_department_assigns_org_code", func(mt *mtest.T) {
		founder := makeSeededUser("founder", "founder", "Founder", "pass123")
		users := &stubUserController{users: map[string]*model.User{founder.UserID: founder}}
		contacts := &stubContactDB{}
		tokens := token.New(1, "admin-test-secret")
		api := NewAdminApi(users, contacts, nil, nil, tokens, []string{founder.Account}, &testOrgJournal{})
		api.orgReader = newOrgPageReader(mt.DB)

		r := gin.New()
		registerAdminRoutes(r, api)

		jwt, _, err := tokens.CreateAccessToken(token.AccessClaims{UserID: founder.UserID}, tokens.Expires)
		if err != nil {
			t.Fatal(err)
		}

		// 1. Call POST /admin/org/upsert_department on an empty database (no orgCode yet).
		upsertReq := httptest.NewRequest(http.MethodPost, "/admin/org/upsert_department", strings.NewReader(`{"path":"研发中心/基础平台组","sortOrder":1}`))
		upsertReq.Header.Set("Content-Type", "application/json")
		upsertReq.Header.Set("token", jwt)
		upsertRec := httptest.NewRecorder()
		r.ServeHTTP(upsertRec, upsertReq)
		if upsertRec.Code != http.StatusOK {
			t.Fatalf("POST /admin/org/upsert_department failed HTTP %d: %s", upsertRec.Code, upsertRec.Body.String())
		}
		var upsertResp struct {
			ErrCode int `json:"errCode"`
			Data    struct {
				Departments []model.OrgDepartment `json:"departments"`
			} `json:"data"`
		}
		if err := json.Unmarshal(upsertRec.Body.Bytes(), &upsertResp); err != nil || upsertResp.ErrCode != 0 || len(upsertResp.Data.Departments) != 2 {
			t.Fatalf("unexpected upsert response: err=%v body=%s", err, upsertRec.Body.String())
		}

		// 2. Verify GET /admin/org/snapshot returns non-empty orgCode (O00001+) and created departments.
		snapReq := httptest.NewRequest(http.MethodGet, "/admin/org/snapshot", nil)
		snapReq.Header.Set("token", jwt)
		snapRec := httptest.NewRecorder()
		r.ServeHTTP(snapRec, snapReq)
		if snapRec.Code != http.StatusOK {
			t.Fatalf("GET /admin/org/snapshot failed HTTP %d: %s", snapRec.Code, snapRec.Body.String())
		}
		var snapResp struct {
			ErrCode int `json:"errCode"`
			Data    struct {
				OrgCode     string           `json:"orgCode"`
				Departments []orgDeptPayload `json:"departments"`
			} `json:"data"`
		}
		if err := json.Unmarshal(snapRec.Body.Bytes(), &snapResp); err != nil || snapResp.ErrCode != 0 {
			t.Fatalf("unexpected snapshot response: err=%v body=%s", err, snapRec.Body.String())
		}
		if !strings.HasPrefix(snapResp.Data.OrgCode, "O00001") || len(snapResp.Data.Departments) != 2 {
			t.Fatalf("expected non-empty O00001 orgCode and 2 depts in snapshot, got %+v", snapResp.Data)
		}

		// 3. Verify GET /admin/org/overview returns the same non-empty orgCode (O00001+) and departments.
		mt.AddMockResponses(
			mtest.CreateCursorResponse(0, mt.DB.Name()+".user_department_member", mtest.FirstBatch, bson.D{}),
			mtest.CreateCursorResponse(0, mt.DB.Name()+".user", mtest.FirstBatch, bson.D{{Key: "n", Value: int64(1)}}),
			mtest.CreateSuccessResponse(bson.E{Key: "values", Value: bson.A{}}),
			mtest.CreateCursorResponse(0, mt.DB.Name()+".user", mtest.FirstBatch, bson.D{{Key: "n", Value: int64(0)}}),
			mtest.CreateCursorResponse(0, mt.DB.Name()+".org_employee_record", mtest.FirstBatch, bson.D{{Key: "n", Value: int64(0)}}),
		)
		overReq := httptest.NewRequest(http.MethodGet, "/admin/org/overview", nil)
		overReq.Header.Set("token", jwt)
		overRec := httptest.NewRecorder()
		r.ServeHTTP(overRec, overReq)
		if overRec.Code != http.StatusOK {
			t.Fatalf("GET /admin/org/overview failed HTTP %d: %s", overRec.Code, overRec.Body.String())
		}
		var overResp struct {
			ErrCode int `json:"errCode"`
			Data    struct {
				OrgCode     string           `json:"orgCode"`
				Departments []orgDeptPayload `json:"departments"`
			} `json:"data"`
		}
		if err := json.Unmarshal(overRec.Body.Bytes(), &overResp); err != nil || overResp.ErrCode != 0 {
			t.Fatalf("unexpected overview response: err=%v body=%s", err, overRec.Body.String())
		}
		if !strings.HasPrefix(overResp.Data.OrgCode, "O00001") || len(overResp.Data.Departments) != 2 {
			t.Fatalf("expected non-empty O00001 orgCode and 2 depts in overview, got %+v", overResp.Data)
		}
	})
}
