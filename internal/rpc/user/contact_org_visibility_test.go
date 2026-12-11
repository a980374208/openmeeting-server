package user

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/contactrpc"
	"github.com/openimsdk/tools/errs"
)

type visibilityStubContactDB struct {
	orgTreeMemberCounts           bool
	crossDepartmentProfileDetails *bool
	depts                         []*model.OrgDepartment
	members                       []*model.UserDepartmentMember
	empRecords                    []*model.OrgEmployeeRecord
	version                       int64
	memberVisibility              string
	singleDeptCalls               int
	batchDeptCalls                int
}

func (s *visibilityStubContactDB) ListDepartments(_ context.Context) ([]*model.OrgDepartment, int64, error) {
	return s.depts, s.version, nil
}
func (s *visibilityStubContactDB) GetDepartment(_ context.Context, deptID string) (*model.OrgDepartment, error) {
	for _, d := range s.depts {
		if d.DeptID == deptID {
			return d, nil
		}
	}
	return nil, errs.ErrRecordNotFound
}
func (s *visibilityStubContactDB) UpsertDepartment(_ context.Context, _ *model.OrgDepartment) error {
	return nil
}
func (s *visibilityStubContactDB) EnsureDepartmentPath(_ context.Context, _ string) ([]*model.OrgDepartment, error) {
	return nil, nil
}
func (s *visibilityStubContactDB) SetUserDepartments(_ context.Context, _ string, _ []string, _ bool) error {
	return nil
}
func (s *visibilityStubContactDB) ListDepartmentMembers(_ context.Context, deptID string, _, _ int64) ([]*model.UserDepartmentMember, int64, error) {
	var out []*model.UserDepartmentMember
	for _, m := range s.members {
		if m.DeptID == deptID {
			out = append(out, m)
		}
	}
	return out, int64(len(out)), nil
}
func (s *visibilityStubContactDB) ListAllDepartmentMembers(_ context.Context) ([]*model.UserDepartmentMember, error) {
	return s.members, nil
}
func (s *visibilityStubContactDB) ListUserDepartments(_ context.Context, userID string) ([]*model.UserDepartmentMember, error) {
	s.singleDeptCalls++
	var out []*model.UserDepartmentMember
	for _, m := range s.members {
		if m.UserID == userID {
			out = append(out, m)
		}
	}
	return out, nil
}
func (s *visibilityStubContactDB) ListUsersDepartments(_ context.Context, userIDs []string) (map[string][]*model.UserDepartmentMember, error) {
	s.batchDeptCalls++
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
func (s *visibilityStubContactDB) ReplaceOrgSnapshot(_ context.Context, _ []*model.OrgDepartment, _ []*model.UserDepartmentMember, minVersion int64) (int64, error) {
	return minVersion, nil
}
func (s *visibilityStubContactDB) BumpOrgTreeVersion(_ context.Context, minVersion int64) (int64, error) {
	return minVersion, nil
}
func (s *visibilityStubContactDB) GetOrgTreeMemberCounts(_ context.Context) (bool, error) {
	return s.orgTreeMemberCounts, nil
}
func (s *visibilityStubContactDB) SetOrgTreeMemberCounts(_ context.Context, show bool) error {
	s.orgTreeMemberCounts = show
	return nil
}
func (s *visibilityStubContactDB) GetCrossDepartmentProfileDetails(_ context.Context) (bool, error) {
	return s.crossDepartmentProfileDetails == nil || *s.crossDepartmentProfileDetails, nil
}
func (s *visibilityStubContactDB) SetCrossDepartmentProfileDetails(_ context.Context, show bool) error {
	s.crossDepartmentProfileDetails = &show
	return nil
}
func (s *visibilityStubContactDB) GetOrgMemberVisibility(_ context.Context) (string, error) {
	return model.NormalizeOrgMemberVisibility(s.memberVisibility), nil
}
func (s *visibilityStubContactDB) SetOrgMemberVisibility(_ context.Context, visibility string) error {
	s.memberVisibility = model.NormalizeOrgMemberVisibility(visibility)
	return nil
}
func (s *visibilityStubContactDB) EnsureOrgCode(_ context.Context) (string, error) {
	return "O00001", nil
}
func (s *visibilityStubContactDB) AllocateDeptCode(_ context.Context) (string, error) {
	return "D00001", nil
}
func (s *visibilityStubContactDB) AllocateEmployeeNo(_ context.Context) (string, error) {
	return "E00001", nil
}
func (s *visibilityStubContactDB) CreateEmployeeRecord(_ context.Context, rec *model.OrgEmployeeRecord) error {
	s.empRecords = append(s.empRecords, rec)
	return nil
}
func (s *visibilityStubContactDB) UpdateActiveEmployeeRecord(_ context.Context, _, _, _ string, _ []string) error {
	return nil
}
func (s *visibilityStubContactDB) MarkEmployeeRecordRemoved(_ context.Context, _ string, _ int64, _, _, _ string, _ []string) (int64, error) {
	return 0, nil
}
func (s *visibilityStubContactDB) ListUserEmployeeRecords(_ context.Context, userID string) ([]*model.OrgEmployeeRecord, error) {
	var out []*model.OrgEmployeeRecord
	for _, r := range s.empRecords {
		if r.UserID == userID {
			out = append(out, r)
		}
	}
	return out, nil
}
func (s *visibilityStubContactDB) ListAllEmployeeRecords(_ context.Context) ([]*model.OrgEmployeeRecord, error) {
	return s.empRecords, nil
}
func (s *visibilityStubContactDB) ListRelations(_ context.Context, _ string, _ int64) ([]*model.ContactRelation, error) {
	return nil, nil
}
func (s *visibilityStubContactDB) GetRelation(_ context.Context, _, _ string) (*model.ContactRelation, error) {
	return nil, errs.ErrRecordNotFound
}
func (s *visibilityStubContactDB) EnsurePersonalContact(_ context.Context, owner, target string) (*model.ContactRelation, error) {
	return &model.ContactRelation{OwnerUserID: owner, TargetUserID: target, SourceType: model.ContactSourcePersonalAdd}, nil
}
func (s *visibilityStubContactDB) UpsertRelation(_ context.Context, _ *model.ContactRelation) error {
	return nil
}
func (s *visibilityStubContactDB) RemoveRelation(_ context.Context, _, _ string) error { return nil }
func (s *visibilityStubContactDB) IsBlocked(_ context.Context, _, _ string) (bool, error) {
	return false, nil
}
func (s *visibilityStubContactDB) ListGroups(_ context.Context, _ string) ([]*model.ContactGroup, error) {
	return nil, nil
}
func (s *visibilityStubContactDB) UpsertGroup(_ context.Context, _ *model.ContactGroup) error {
	return nil
}
func (s *visibilityStubContactDB) DeleteGroup(_ context.Context, _, _ string) error { return nil }
func (s *visibilityStubContactDB) CreateRequest(_ context.Context, _ *model.ContactRequest) error {
	return nil
}
func (s *visibilityStubContactDB) GetRequest(_ context.Context, _ string) (*model.ContactRequest, error) {
	return nil, errs.ErrRecordNotFound
}
func (s *visibilityStubContactDB) FindPendingRequest(_ context.Context, _, _ string) (*model.ContactRequest, error) {
	return nil, nil
}
func (s *visibilityStubContactDB) UpdateRequestStatus(_ context.Context, _ string, _, _ int32, _ int64) (bool, error) {
	return false, nil
}
func (s *visibilityStubContactDB) ListRequests(_ context.Context, _ string, _ int64) ([]*model.ContactRequest, error) {
	return nil, nil
}

func TestOrgTreeVisibilityOnlyForOrgMembers(t *testing.T) {
	db := &visibilityStubContactDB{
		version: 1001,
		depts: []*model.OrgDepartment{
			{DeptID: "dept_rd", ParentID: "", Name: "研发部", AncestorPath: "/", Version: 1001},
		},
		members: []*model.UserDepartmentMember{
			{DeptID: "dept_rd", UserID: "u-employee", IsLeader: true},
		},
	}
	srv := &userServer{contactDB: db}

	// 1. User belonging to the org receives the full tree.
	empResp, err := srv.GetOrgTree(context.Background(), &contactrpc.GetOrgTreeReq{
		OperatorUserID: "u-employee",
		ClientVersion:  0,
	})
	if err != nil {
		t.Fatalf("employee GetOrgTree err: %v", err)
	}
	if len(empResp.Departments) != 1 || empResp.NotModified || empResp.TreeVersion != 1001 {
		t.Fatalf("expected 1 dept for employee, got %+v", empResp)
	}

	// 2. External user NOT in any department receives empty departments (NotModified=false).
	extResp, err := srv.GetOrgTree(context.Background(), &contactrpc.GetOrgTreeReq{
		OperatorUserID: "u-external",
		ClientVersion:  1001,
	})
	if err != nil {
		t.Fatalf("external GetOrgTree err: %v", err)
	}
	if len(extResp.Departments) != 0 || extResp.NotModified {
		t.Fatalf("expected empty non-modified response for external user, got %+v", extResp)
	}

	// 3. External user calling GetDeptMembers receives empty list.
	extMemResp, err := srv.GetDeptMembers(context.Background(), &contactrpc.GetDeptMembersReq{
		OperatorUserID: "u-external",
		DeptID:         "dept_rd",
	})
	if err != nil {
		t.Fatalf("external GetDeptMembers err: %v", err)
	}
	if len(extMemResp.Members) != 0 || extMemResp.Total != 0 {
		t.Fatalf("expected empty dept members for external user, got %+v", extMemResp)
	}
}

type profileStubUserCtrl struct {
	users map[string]*model.User
}

func (s *profileStubUserCtrl) FindWithError(_ context.Context, ids []string) ([]*model.User, error) {
	return s.FindByUserIDs(context.Background(), ids)
}
func (s *profileStubUserCtrl) Create(_ context.Context, _ []*model.User) error { return nil }
func (s *profileStubUserCtrl) GetByAccount(_ context.Context, _ string) (*model.User, error) {
	return nil, errs.ErrRecordNotFound
}
func (s *profileStubUserCtrl) StoreToken(_ context.Context, _, _ string) error { return nil }
func (s *profileStubUserCtrl) GetToken(_ context.Context, _ string) (string, error) {
	return "", nil
}
func (s *profileStubUserCtrl) ClearUserToken(_ context.Context, _ string) error { return nil }
func (s *profileStubUserCtrl) GenerateUserID(_ context.Context) (string, error) { return "u1", nil }
func (s *profileStubUserCtrl) TakeByExactIdentifier(_ context.Context, keyword string) (*model.User, error) {
	for _, user := range s.users {
		if user.Account == keyword {
			return user, nil
		}
	}
	return nil, errs.ErrRecordNotFound
}
func (s *profileStubUserCtrl) FindByUserIDs(_ context.Context, ids []string) ([]*model.User, error) {
	var out []*model.User
	for _, id := range ids {
		if u, ok := s.users[id]; ok {
			out = append(out, u)
		}
	}
	return out, nil
}
func (s *profileStubUserCtrl) UpdateProfile(_ context.Context, userID, _ string, update map[string]any) error {
	u, ok := s.users[userID]
	if !ok {
		return errs.ErrRecordNotFound
	}
	if v, ok := update["nickname"].(string); ok {
		u.Nickname = v
	}
	if v, ok := update["email"].(string); ok {
		u.Email = v
	}
	if v, ok := update["phone"].(string); ok {
		u.Phone = v
	}
	if v, ok := update["signature"].(string); ok {
		u.Signature = v
	}
	return nil
}
func (s *profileStubUserCtrl) UpsertByAccount(_ context.Context, _ *model.User) error { return nil }
func (s *profileStubUserCtrl) SearchByPrefix(_ context.Context, _, _ string, _ []string, _, _ int64) ([]*model.User, int64, error) {
	return nil, 0, nil
}
func (s *profileStubUserCtrl) ListAll(_ context.Context, _ string, _, _ int64) ([]*model.User, int64, error) {
	return nil, 0, nil
}
func (s *profileStubUserCtrl) StoreTokenWithTTL(_ context.Context, _, _ string, _ time.Duration) error {
	return nil
}
func (s *profileStubUserCtrl) IncrementAuthEpoch(_ context.Context, _, _ string) (int64, error) {
	return 0, nil
}
func (s *profileStubUserCtrl) UpdateStatusAndBumpEpoch(_ context.Context, _, _ string, _ int32) (int64, error) {
	return 0, nil
}

func TestOrgHistorySelfOnlyAndProfileSelfEdit(t *testing.T) {
	db := &visibilityStubContactDB{
		empRecords: []*model.OrgEmployeeRecord{
			{
				RecordID:      "rec_1",
				OrgCode:       "O00001",
				EmployeeNo:    "E00001",
				UserID:        "u-a",
				Status:        model.OrgEmployeeStatusRemoved,
				JoinedAt:      100,
				RemovedAt:     200,
				RemovedReason: "离职归档",
			},
		},
	}
	userCtrl := &profileStubUserCtrl{
		users: map[string]*model.User{
			"u-a": {UserID: "u-a", Account: "10000", Nickname: "Alice", EmployeeNo: "E00001", JobTitle: "工程师"},
			"u-b": {UserID: "u-b", Account: "10001", Nickname: "Bob"},
		},
	}
	srv := &userServer{contactDB: db, userStorageHandler: userCtrl}

	// 1. Self profile request returns OrgHistory with removal reason.
	selfResp, err := srv.GetUserProfile(context.Background(), &contactrpc.GetUserProfileReq{
		OperatorUserID: "u-a",
		TargetUserID:   "u-a",
	})
	if err != nil {
		t.Fatalf("self GetUserProfile failed: %v", err)
	}
	if len(selfResp.OrgHistory) != 1 || selfResp.OrgHistory[0].EmployeeNo != "E00001" || selfResp.OrgHistory[0].RemovedReason != "离职归档" {
		t.Fatalf("expected self orgHistory visible, got %+v", selfResp.OrgHistory)
	}

	// 2. Peer profile request MUST NOT leak OrgHistory or removal reason.
	peerResp, err := srv.GetUserProfile(context.Background(), &contactrpc.GetUserProfileReq{
		OperatorUserID: "u-b",
		TargetUserID:   "u-a",
	})
	if err != nil {
		t.Fatalf("peer GetUserProfile failed: %v", err)
	}
	if len(peerResp.OrgHistory) != 0 {
		t.Fatalf("expected peer GetUserProfile orgHistory to be empty, got %+v", peerResp.OrgHistory)
	}
	if peerResp.Profile.EmployeeNo != "E00001" {
		t.Fatalf("expected peer to still see user employeeNo E00001, got %q", peerResp.Profile.EmployeeNo)
	}

	// 3. External user (not in org) can freely update nickname, email, phone, signature.
	nick, email, phone, sig := "Bob New", "bob@test.com", "13800138000", "独立开发者"
	updResp, err := srv.UpdateUserProfile(context.Background(), &contactrpc.UpdateUserProfileReq{
		UserID:    "u-b",
		Nickname:  &nick,
		Email:     &email,
		Phone:     &phone,
		Signature: &sig,
	})
	if err != nil {
		t.Fatalf("external UpdateUserProfile failed: %v", err)
	}
	if updResp.Profile.Nickname != nick || updResp.Profile.Email != email || updResp.Profile.Phone != phone || updResp.Profile.Signature != sig {
		t.Fatalf("unexpected updated profile: %+v", updResp.Profile)
	}
}

func TestOrgMemberVisibilityGlobalAndPerDeptOverride(t *testing.T) {
	db := &visibilityStubContactDB{
		version:          2001,
		memberVisibility: model.OrgMemberVisibilityOwnDept,
		depts: []*model.OrgDepartment{
			{DeptID: "dept_sales", ParentID: "dept_business", Name: "销售部", AncestorPath: "/dept_business/", Version: 2001},
			{DeptID: "dept_business", Name: "商业化", AncestorPath: "/", Version: 2001},
			{DeptID: "dept_child", ParentID: "dept_sales", Name: "销售一组", AncestorPath: "/dept_business/dept_sales/", Version: 2001},
			{DeptID: "dept_exec", ParentID: "", Name: "总经办", AncestorPath: "/", MemberVisibility: model.OrgMemberVisibilityAll, Version: 2001},
			{DeptID: "dept_secret", ParentID: "", Name: "保密组", AncestorPath: "/", MemberVisibility: model.OrgMemberVisibilityOwnDept, Version: 2001},
		},
		members: []*model.UserDepartmentMember{
			{DeptID: "dept_sales", UserID: "u-sales"},
			{DeptID: "dept_exec", UserID: "u-exec"},
			{DeptID: "dept_secret", UserID: "u-secret"},
		},
	}
	userCtrl := &profileStubUserCtrl{
		users: map[string]*model.User{
			"u-sales":  {UserID: "u-sales", Account: "1001", Nickname: "Sales", PrimaryDeptIDs: []string{"dept_sales"}},
			"u-exec":   {UserID: "u-exec", Account: "1002", Nickname: "Exec", PrimaryDeptIDs: []string{"dept_exec"}},
			"u-secret": {UserID: "u-secret", Account: "1003", Nickname: "Secret", PrimaryDeptIDs: []string{"dept_secret"}},
		},
	}
	srv := &userServer{contactDB: db, userStorageHandler: userCtrl}

	// Sales sees its own department and the ancestor required to place it in the tree.
	salesTree, err := srv.GetOrgTree(context.Background(), &contactrpc.GetOrgTreeReq{OperatorUserID: "u-sales", ClientVersion: 2001})
	if err != nil || salesTree.NotModified || len(salesTree.Departments) != 2 ||
		salesTree.Departments[0].DeptID != "dept_sales" || salesTree.Departments[1].DeptID != "dept_business" ||
		salesTree.MemberVisibility != model.OrgMemberVisibilityOwnDept {
		t.Fatalf("sales should receive its own branch even with a cached version, got %+v err=%v", salesTree, err)
	}
	for _, dept := range []string{"dept_business", "dept_child"} {
		resp, err := srv.GetDeptMembers(context.Background(), &contactrpc.GetDeptMembersReq{OperatorUserID: "u-sales", DeptID: dept})
		if err != nil || !resp.Restricted || resp.Total != 0 {
			t.Fatalf("sales should be restricted on %s, got %+v err=%v", dept, resp, err)
		}
	}
	for _, scope := range []string{"all", "exact"} {
		resp, err := srv.SearchDirectory(context.Background(), &contactrpc.SearchDirectoryReq{OperatorUserID: "u-sales", Scope: scope, Keyword: "1002"})
		if err != nil || resp.Total != 1 || len(resp.Users) != 1 || resp.Users[0].Account != "1002" ||
			len(resp.Users[0].PrimaryDeptIDs) != 0 || len(resp.Users[0].DepartmentNames) != 0 {
			t.Fatalf("scope %s should return identity only, got %+v err=%v", scope, resp, err)
		}
	}
	salesOwn, err := srv.GetDeptMembers(context.Background(), &contactrpc.GetDeptMembersReq{OperatorUserID: "u-sales", DeptID: "dept_sales"})
	if err != nil || salesOwn.Restricted || len(salesOwn.Members) != 1 {
		t.Fatalf("sales should view own dept members, got %+v err=%v", salesOwn, err)
	}
	salesOther, err := srv.GetDeptMembers(context.Background(), &contactrpc.GetDeptMembersReq{OperatorUserID: "u-sales", DeptID: "dept_exec"})
	if err != nil || !salesOther.Restricted || len(salesOther.Members) != 0 {
		t.Fatalf("sales should be restricted on dept_exec, got %+v err=%v", salesOther, err)
	}

	userCtrl.users["u-exec"].EmployeeNo = "E00002"
	userCtrl.users["u-exec"].JobTitle = "负责人"
	userCtrl.users["u-exec"].Email = "exec@example.com"
	req := &contactrpc.GetUserProfileReq{OperatorUserID: "u-sales", TargetUserID: "u-exec"}
	shown, err := srv.GetUserProfile(context.Background(), req)
	if err != nil || shown.Profile.EmployeeNo != "E00002" || shown.Profile.JobTitle != "负责人" ||
		len(shown.Profile.DepartmentNames) != 1 || shown.Profile.DepartmentNames[0] != "总经办" || shown.Profile.Email != "" {
		t.Fatalf("default should show cross-department work details only, got %+v err=%v", shown, err)
	}
	if err := db.SetCrossDepartmentProfileDetails(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	hidden, err := srv.GetUserProfile(context.Background(), req)
	if err != nil || hidden.Profile.EmployeeNo != "" || hidden.Profile.JobTitle != "" ||
		len(hidden.Profile.PrimaryDeptIDs) != 0 || len(hidden.Profile.DepartmentNames) != 0 {
		t.Fatalf("disabled policy should hide cross-department work details, got %+v err=%v", hidden, err)
	}
	self, err := srv.GetUserProfile(context.Background(), &contactrpc.GetUserProfileReq{OperatorUserID: "u-exec"})
	if err != nil || self.Profile.EmployeeNo != "E00002" {
		t.Fatalf("user should retain access to their own details, got %+v err=%v", self, err)
	}

	// 2. Exec dept has per-dept override = all: Exec sees full org tree AND all departments' members.
	execTree, err := srv.GetOrgTree(context.Background(), &contactrpc.GetOrgTreeReq{OperatorUserID: "u-exec"})
	if err != nil || len(execTree.Departments) != 5 || execTree.MemberVisibility != model.OrgMemberVisibilityAll {
		t.Fatalf("exec should see full tree with effective all, got %+v err=%v", execTree, err)
	}
	execViewSales, err := srv.GetDeptMembers(context.Background(), &contactrpc.GetDeptMembersReq{OperatorUserID: "u-exec", DeptID: "dept_sales"})
	if err != nil || execViewSales.Restricted || len(execViewSales.Members) != 1 {
		t.Fatalf("exec (override=all) should view dept_sales members, got %+v err=%v", execViewSales, err)
	}

	// 3. Switch org default = all: Sales (inherits) can now view dept_secret,
	//    while Secret (per-dept override=own_dept) STILL cannot view dept_sales!
	db.memberVisibility = model.OrgMemberVisibilityAll
	salesViewSecret, err := srv.GetDeptMembers(context.Background(), &contactrpc.GetDeptMembersReq{OperatorUserID: "u-sales", DeptID: "dept_secret"})
	if err != nil || salesViewSecret.Restricted || len(salesViewSecret.Members) != 1 {
		t.Fatalf("sales (org default=all) should view dept_secret members, got %+v err=%v", salesViewSecret, err)
	}
	secretViewSales, err := srv.GetDeptMembers(context.Background(), &contactrpc.GetDeptMembersReq{OperatorUserID: "u-secret", DeptID: "dept_sales"})
	if err != nil || !secretViewSales.Restricted || len(secretViewSales.Members) != 0 {
		t.Fatalf("secret (override=own_dept) must still be restricted on dept_sales, got %+v err=%v", secretViewSales, err)
	}
	db.depts[1].MemberVisibility = model.OrgMemberVisibilityOwnDept
	inherited, err := srv.GetDeptMembers(context.Background(), &contactrpc.GetDeptMembersReq{OperatorUserID: "u-sales", DeptID: "dept_secret"})
	if err != nil || !inherited.Restricted || inherited.Total != 0 {
		t.Fatalf("sales should inherit the parent restriction over the org default, got %+v err=%v", inherited, err)
	}

}

func TestOrgTreeDescendantMemberCounts(t *testing.T) {
	db := &visibilityStubContactDB{
		memberVisibility: model.OrgMemberVisibilityOwnDept,
		depts: []*model.OrgDepartment{
			{DeptID: "root"},
			{DeptID: "branch", ParentID: "root"},
			{DeptID: "team", ParentID: "branch"},
			{DeptID: "other", ParentID: "branch", MemberVisibility: model.OrgMemberVisibilityAll},
		},
		members: []*model.UserDepartmentMember{
			{DeptID: "team", UserID: "restricted"},
			{DeptID: "team", UserID: "colleague"},
			{DeptID: "other", UserID: "colleague"},
			{DeptID: "other", UserID: "unrestricted"},
			{DeptID: "branch", UserID: "manager"},
		},
	}
	server := &userServer{contactDB: db}
	tree := func(userID string) []contactrpc.OrgDepartmentDTO {
		t.Helper()
		resp, err := server.GetOrgTree(context.Background(), &contactrpc.GetOrgTreeReq{OperatorUserID: userID})
		if err != nil {
			t.Fatal(err)
		}
		return resp.Departments
	}
	if got := tree("restricted"); len(got) != 3 || got[0].DescendantMemberCount != nil {
		t.Fatalf("default tree should omit member counts: %+v", got)
	}
	db.orgTreeMemberCounts = true
	for _, tc := range []struct {
		userID string
		root   int
		branch int
		size   int
	}{{"restricted", 2, 2, 3}, {"unrestricted", 4, 3, 4}} {
		got := tree(tc.userID)
		if len(got) != tc.size || got[0].DescendantMemberCount == nil || *got[0].DescendantMemberCount != tc.root ||
			got[1].DescendantMemberCount == nil || *got[1].DescendantMemberCount != tc.branch || got[2].DescendantMemberCount != nil {
			t.Fatalf("unexpected descendant member counts for %s: %+v", tc.userID, got)
		}
	}
}

type contactApprovalStore struct {
	visibilityStubContactDB
	request   *model.ContactRequest
	relations map[[2]string]*model.ContactRelation
	failOwner string
}

func (s *contactApprovalStore) CreateRequest(_ context.Context, req *model.ContactRequest) error {
	copy := *req
	s.request = &copy
	return nil
}

func (s *contactApprovalStore) FindPendingRequest(_ context.Context, from, to string) (*model.ContactRequest, error) {
	if s.request != nil && s.request.FromUserID == from && s.request.ToUserID == to &&
		(s.request.Status == model.ContactRequestPending || s.request.Status == model.ContactRequestAccepting) {
		return s.GetRequest(context.Background(), s.request.RequestID)
	}
	return nil, nil
}

func (s *contactApprovalStore) GetRequest(_ context.Context, id string) (*model.ContactRequest, error) {
	if s.request == nil || s.request.RequestID != id {
		return nil, errs.ErrRecordNotFound
	}
	copy := *s.request
	return &copy, nil
}

func (s *contactApprovalStore) UpdateRequestStatus(_ context.Context, id string, expected, status int32, handledAt int64) (bool, error) {
	if s.request == nil || s.request.RequestID != id || s.request.Status != expected {
		return false, nil
	}
	s.request.Status = status
	s.request.HandledAt = handledAt
	return true, nil
}

func (s *contactApprovalStore) EnsurePersonalContact(_ context.Context, owner, target string) (*model.ContactRelation, error) {
	if owner == s.failOwner {
		return nil, errs.ErrInternalServer
	}
	key := [2]string{owner, target}
	relation := s.relations[key]
	if relation == nil {
		relation = &model.ContactRelation{OwnerUserID: owner, TargetUserID: target}
		s.relations[key] = relation
	}
	relation.SourceType = model.ContactSourcePersonalAdd
	return relation, nil
}

func TestContactApprovalRequiredWithinAndAcrossDepartments(t *testing.T) {
	for _, dept := range []string{"same", "different", ""} {
		db := &contactApprovalStore{relations: make(map[[2]string]*model.ContactRelation)}
		showWork := false
		db.crossDepartmentProfileDetails = &showWork
		db.memberVisibility = model.OrgMemberVisibilityOwnDept
		db.depts = []*model.OrgDepartment{{DeptID: "same"}, {DeptID: "different"}}
		db.members = []*model.UserDepartmentMember{{DeptID: "same", UserID: "sender"}}
		if dept != "" {
			db.members = append(db.members, &model.UserDepartmentMember{DeptID: dept, UserID: "recipient"})
		}
		s := &userServer{contactDB: db, userStorageHandler: &profileStubUserCtrl{users: map[string]*model.User{
			"sender":    {UserID: "sender", Email: "sender@example.invalid", EmployeeNo: "S1"},
			"recipient": {UserID: "recipient", Email: "recipient@example.invalid", EmployeeNo: "R1"},
		}}}
		ctx := context.Background()
		if _, err := s.UpsertContactRelation(ctx, &contactrpc.UpsertContactRelationReq{OwnerUserID: "sender", TargetUserID: "recipient"}); err == nil {
			t.Fatal("direct upsert bypassed approval")
		}
		send := &contactrpc.SendContactRequestReq{FromUserID: "sender", ToUserID: "recipient"}
		sent, err := s.SendContactRequest(ctx, send)
		if err != nil || sent.AutoAccepted || sent.Request == nil || sent.Request.Status != model.ContactRequestPending || len(db.relations) != 0 {
			t.Fatalf("send should create only a pending request for dept %q: %+v, %v", dept, sent, err)
		}
		if dept == "different" && (sent.Request.ToProfile == nil || sent.Request.FromProfile == nil ||
			sent.Request.ToProfile.EmployeeNo != "" || sent.Request.ToProfile.Email != "" ||
			sent.Request.FromProfile.EmployeeNo != "S1") {
			t.Fatal("pending request did not apply the sender's view")
		}
		repeated, err := s.SendContactRequest(ctx, send)
		if err != nil || repeated.Request.RequestID != sent.Request.RequestID {
			t.Fatalf("a repeat should reuse the pending request: %+v, %v", repeated, err)
		}
		handle := &contactrpc.HandleContactRequestReq{OperatorUserID: "sender", RequestID: sent.Request.RequestID, Accept: true}
		if _, err := s.HandleContactRequest(ctx, handle); err == nil {
			t.Fatal("sender accepted their own request")
		}
		handle.OperatorUserID = "recipient"
		db.failOwner = "sender"
		if _, err := s.HandleContactRequest(ctx, handle); err == nil || db.request.Status == model.ContactRequestAccepted {
			t.Fatal("acceptance reported success before both contacts were saved")
		}
		db.failOwner = ""
		accepted, err := s.HandleContactRequest(ctx, handle)
		if err != nil || accepted.Request.Status != model.ContactRequestAccepted || len(db.relations) != 2 ||
			db.relations[[2]string{"sender", "recipient"}] == nil || db.relations[[2]string{"recipient", "sender"}] == nil {
			t.Fatalf("recipient approval should establish both contacts: %+v, %v", accepted, err)
		}
		if dept == "different" && (accepted.Relation == nil || accepted.Relation.Profile == nil ||
			accepted.Relation.Profile.EmployeeNo != "" || accepted.Relation.Profile.Email != "sender@example.invalid" ||
			accepted.Request.ToProfile == nil || accepted.Request.ToProfile.EmployeeNo != "R1") {
			t.Fatal("accepted request did not apply the recipient's cross-department policy")
		}
	}
}

type profileRelations struct {
	visibilityStubContactDB
	relation *model.ContactRelation
	rels     map[[2]string]*model.ContactRelation
	requests []*model.ContactRequest
}

func (s *profileRelations) GetRelation(_ context.Context, owner, target string) (*model.ContactRelation, error) {
	if s.rels != nil {
		if r, ok := s.rels[[2]string{owner, target}]; ok && r != nil {
			return r, nil
		}
		return nil, errs.ErrRecordNotFound
	}
	if s.relation == nil {
		return nil, errs.ErrRecordNotFound
	}
	return s.relation, nil
}
func (s *profileRelations) UpsertRelation(_ context.Context, r *model.ContactRelation) error {
	if s.rels != nil {
		cp := *r
		s.rels[[2]string{r.OwnerUserID, r.TargetUserID}] = &cp
		return nil
	}
	s.relation = r
	return nil
}
func (s *profileRelations) RemoveRelation(_ context.Context, owner, target string) error {
	if s.rels != nil {
		delete(s.rels, [2]string{owner, target})
		return nil
	}
	s.relation = nil
	return nil
}
func (s *profileRelations) ListRelations(_ context.Context, owner string, _ int64) ([]*model.ContactRelation, error) {
	if s.rels != nil {
		var out []*model.ContactRelation
		for k, r := range s.rels {
			if k[0] == owner && r != nil {
				out = append(out, r)
			}
		}
		return out, nil
	}
	if s.relation == nil {
		return nil, nil
	}
	return []*model.ContactRelation{s.relation}, nil
}
func (s *profileRelations) ListRequests(_ context.Context, userID string, _ int64) ([]*model.ContactRequest, error) {
	var out []*model.ContactRequest
	for _, r := range s.requests {
		if r.FromUserID == userID || r.ToUserID == userID {
			out = append(out, r)
		}
	}
	return out, nil
}

type profileSearchUsers struct{ *profileStubUserCtrl }

func (s profileSearchUsers) SearchByPrefix(_ context.Context, keyword string, deptID string, restrictIDs []string, _, _ int64) ([]*model.User, int64, error) {
	var allowed map[string]struct{}
	if restrictIDs != nil {
		allowed = make(map[string]struct{}, len(restrictIDs))
		for _, id := range restrictIDs {
			allowed[id] = struct{}{}
		}
	}
	kw := strings.ToLower(strings.TrimSpace(keyword))
	var out []*model.User
	for _, u := range s.users {
		if allowed != nil {
			if _, ok := allowed[u.UserID]; !ok {
				continue
			}
		}
		if deptID != "" {
			inDept := false
			for _, d := range u.PrimaryDeptIDs {
				if d == deptID {
					inDept = true
					break
				}
			}
			if !inDept {
				continue
			}
		}
		if kw != "" &&
			!strings.Contains(strings.ToLower(u.Account), kw) &&
			!strings.Contains(strings.ToLower(u.Nickname), kw) {
			continue
		}
		out = append(out, u)
	}
	return out, int64(len(out)), nil
}
func TestCrossDepartmentProjections(t *testing.T) {
	show := false
	db := &profileRelations{visibilityStubContactDB: visibilityStubContactDB{crossDepartmentProfileDetails: &show,
		memberVisibility: "own_dept", depts: []*model.OrgDepartment{{DeptID: "a"}, {DeptID: "b"}},
		members: []*model.UserDepartmentMember{{UserID: "me", DeptID: "a"}, {UserID: "peer", DeptID: "b"}}}}
	peer := &model.User{UserID: "peer", Account: "peer", EmployeeNo: "E123", JobTitle: "role", Email: "test@example.invalid", Phone: "1234", PrimaryDeptIDs: []string{"b"}}
	srv := &userServer{contactDB: db, userStorageHandler: profileSearchUsers{&profileStubUserCtrl{users: map[string]*model.User{"peer": peer}}}}
	ctx := context.Background()
	check := func(p *contactrpc.UserProfileDTO, private bool) {
		t.Helper()
		if p == nil || p.EmployeeNo != "" || p.JobTitle != "" || len(p.PrimaryDeptIDs) != 0 || len(p.DepartmentNames) != 0 || (private && (p.Email != "" || p.Phone != "")) {
			t.Fatal("profile field policy mismatch")
		}
	}
	block := true
	res, err := srv.UpsertContactRelation(ctx, &contactrpc.UpsertContactRelationReq{OwnerUserID: "me", TargetUserID: "peer", IsBlocked: &block})
	if err != nil {
		t.Fatal(err)
	}
	check(res.Relation.Profile, true)
	detail, err := srv.GetUserProfile(ctx, &contactrpc.GetUserProfileReq{OperatorUserID: "me", TargetUserID: "peer"})
	if err != nil {
		t.Fatal(err)
	}
	check(&detail.Profile, true)
	snap, err := srv.SyncContactSnapshot(ctx, &contactrpc.SyncContactSnapshotReq{UserID: "me"})
	if err != nil {
		t.Fatal(err)
	}
	check(snap.Contacts[0].Profile, true)
	db.relation.SourceType = model.ContactSourcePersonalAdd
	db.relation.IsBlocked = false
	db.memberVisibility = "all"
	for _, scope := range []string{"contacts", "org", "exact", "all"} {
		res, err := srv.SearchDirectory(ctx, &contactrpc.SearchDirectoryReq{OperatorUserID: "me", Scope: scope, Keyword: "peer"})
		if err != nil || len(res.Users) != 1 {
			t.Fatal(scope, err)
		}
		check(&res.Users[0], false)
	}
	snap, err = srv.SyncContactSnapshot(ctx, &contactrpc.SyncContactSnapshotReq{UserID: "me"})
	if err != nil {
		t.Fatal(err)
	}
	check(snap.Contacts[0].Profile, false)
	db.members = append(db.members, &model.UserDepartmentMember{UserID: "peer", DeptID: "a"})
	detail, err = srv.GetUserProfile(ctx, &contactrpc.GetUserProfileReq{OperatorUserID: "me", TargetUserID: "peer"})
	if err != nil || detail.Profile.EmployeeNo != "E123" {
		t.Fatal("shared department lost work details", err)
	}
}

func TestRestrictedSearchIncludesAcceptedFriendsAndGuardsBlockOnly(t *testing.T) {
	showWork := false
	db := &profileRelations{
		visibilityStubContactDB: visibilityStubContactDB{
			crossDepartmentProfileDetails: &showWork,
			memberVisibility:              model.OrgMemberVisibilityOwnDept,
			depts: []*model.OrgDepartment{
				{DeptID: "dept_a", Name: "Dept A"},
				{DeptID: "dept_b", Name: "Dept B"},
			},
			members: []*model.UserDepartmentMember{
				{UserID: "me", DeptID: "dept_a"},
				{UserID: "friend", DeptID: "dept_b"},
				{UserID: "blocked_only", DeptID: "dept_b"},
				{UserID: "blocked_friend", DeptID: "dept_b"},
				{UserID: "stranger", DeptID: "dept_b"},
			},
		},
		rels: map[[2]string]*model.ContactRelation{
			{"me", "friend"}: {
				OwnerUserID: "me", TargetUserID: "friend", SourceType: model.ContactSourcePersonalAdd, IsBlocked: false,
			},
			{"me", "blocked_only"}: {
				OwnerUserID: "me", TargetUserID: "blocked_only", SourceType: model.ContactSourceBlockOnly, IsBlocked: true,
			},
			{"me", "blocked_friend"}: {
				OwnerUserID: "me", TargetUserID: "blocked_friend", SourceType: model.ContactSourcePersonalAdd, IsBlocked: true,
			},
		},
		requests: []*model.ContactRequest{
			{RequestID: "req_acc", FromUserID: "friend", ToUserID: "me", Status: model.ContactRequestAccepted},
			{RequestID: "req_pend", FromUserID: "stranger", ToUserID: "me", Status: model.ContactRequestPending},
		},
	}
	users := map[string]*model.User{
		"me":             {UserID: "me", Account: "me_acc", Nickname: "Me", PrimaryDeptIDs: []string{"dept_a"}},
		"friend":         {UserID: "friend", Account: "peer_friend", Nickname: "Peer Friend", EmployeeNo: "E10", JobTitle: "Eng", Email: "f@example.invalid", Phone: "111", PrimaryDeptIDs: []string{"dept_b"}},
		"blocked_only":   {UserID: "blocked_only", Account: "peer_block_only", Nickname: "Peer BlockOnly", Email: "bo@example.invalid", PrimaryDeptIDs: []string{"dept_b"}},
		"blocked_friend": {UserID: "blocked_friend", Account: "peer_block_friend", Nickname: "Peer BlockFriend", Email: "bf@example.invalid", PrimaryDeptIDs: []string{"dept_b"}},
		"stranger":       {UserID: "stranger", Account: "peer_stranger", Nickname: "Peer Stranger", EmployeeNo: "E20", JobTitle: "PM", Email: "s@example.invalid", Phone: "222", PrimaryDeptIDs: []string{"dept_b"}},
	}
	srv := &userServer{
		contactDB:          db,
		userStorageHandler: profileSearchUsers{&profileStubUserCtrl{users: users}},
	}
	ctx := context.Background()

	// 1. Restricted SearchDirectory(scope="all") finds accepted cross-dept friend with Email/Phone,
	//    while hiding cross-dept work details and excluding blocked / stranger accounts.
	searchResp, err := srv.SearchDirectory(ctx, &contactrpc.SearchDirectoryReq{
		OperatorUserID: "me",
		Scope:          "all",
		Keyword:        "peer_",
	})
	if err != nil {
		t.Fatalf("SearchDirectory failed: %v", err)
	}
	if len(searchResp.Users) != 1 || searchResp.Users[0].UserID != "friend" {
		t.Fatalf("expected only accepted friend in restricted scope=all prefix search, got %+v", searchResp.Users)
	}
	fp := searchResp.Users[0]
	if fp.Email != "f@example.invalid" || fp.Phone != "111" ||
		fp.EmployeeNo != "" || fp.JobTitle != "" || len(fp.PrimaryDeptIDs) != 0 || len(fp.DepartmentNames) != 0 {
		t.Fatalf("unexpected friend projection in SearchDirectory: %+v", fp)
	}

	// 2. UpsertContactRelation on BlockOnly rejects favorite / remark / groupIDs.
	fav := true
	if _, err := srv.UpsertContactRelation(ctx, &contactrpc.UpsertContactRelationReq{
		OwnerUserID: "me", TargetUserID: "blocked_only", IsFavorite: &fav,
	}); err == nil {
		t.Fatal("expected setting IsFavorite on BlockOnly relation to fail")
	}
	block := true
	remark := "should fail"
	if _, err := srv.UpsertContactRelation(ctx, &contactrpc.UpsertContactRelationReq{
		OwnerUserID: "me", TargetUserID: "blocked_only", IsBlocked: &block, Remark: &remark,
	}); err == nil {
		t.Fatal("expected setting Remark on BlockOnly relation to fail")
	}
	if _, err := srv.UpsertContactRelation(ctx, &contactrpc.UpsertContactRelationReq{
		OwnerUserID: "me", TargetUserID: "blocked_only", IsBlocked: &block, HasGroupIDs: true, GroupIDs: []string{"grp1"},
	}); err == nil {
		t.Fatal("expected setting GroupIDs on BlockOnly relation to fail")
	}

	// 3. ListContactRequests exposes Email/Phone for accepted friend (still hiding cross-dept work details),
	//    and hides Email/Phone for pending non-friend request.
	db.singleDeptCalls = 0
	db.batchDeptCalls = 0
	reqResp, err := srv.ListContactRequests(ctx, &contactrpc.ListContactRequestsReq{UserID: "me"})
	if err != nil {
		t.Fatalf("ListContactRequests failed: %v", err)
	}
	// singleDeptCalls==1 is only viewer's own profileView lookup; all target profiles come from 1 batched ListUsersDepartments call.
	if db.singleDeptCalls != 1 || db.batchDeptCalls != 1 {
		t.Fatalf("expected 1 viewer lookup + 1 batched ListUsersDepartments call without per-item N+1 queries, got single=%d batch=%d", db.singleDeptCalls, db.batchDeptCalls)
	}
	if len(reqResp.Requests) != 2 || reqResp.PendingCount != 1 {
		t.Fatalf("unexpected requests list: %+v", reqResp)
	}
	for _, r := range reqResp.Requests {
		switch r.RequestID {
		case "req_acc":
			if r.FromProfile == nil || r.FromProfile.Email != "f@example.invalid" || r.FromProfile.Phone != "111" ||
				r.FromProfile.EmployeeNo != "" || r.FromProfile.JobTitle != "" {
				t.Fatalf("accepted request profile mismatch: %+v", r.FromProfile)
			}
		case "req_pend":
			if r.FromProfile == nil || r.FromProfile.Email != "" || r.FromProfile.Phone != "" ||
				r.FromProfile.EmployeeNo != "" || r.FromProfile.JobTitle != "" {
				t.Fatalf("pending request leaked profile details: %+v", r.FromProfile)
			}
		default:
			t.Fatalf("unexpected request id: %s", r.RequestID)
		}
	}
}
