package admin

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/tools/apiresp"
	"github.com/openimsdk/tools/errs"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const orgPageSize int64 = 100

type orgPageReader struct {
	users, departments, members, records *mongo.Collection
}

// Repair data created before employee numbers and department codes were assigned on writes.
// The management views stay read-only with respect to member profiles and history.
func (a *ApiAdmin) backfillLegacyOrg(ctx context.Context) error {
	depts, _, err := a.contactDB.ListDepartments(ctx)
	if err != nil || len(depts) == 0 {
		return err
	}
	members, err := a.contactDB.ListAllDepartmentMembers(ctx)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(members))
	seen := make(map[string]bool, len(members))
	for _, member := range members {
		if !seen[member.UserID] {
			seen[member.UserID] = true
			ids = append(ids, member.UserID)
		}
	}
	users, err := a.findOrgUsersByID(ctx, ids)
	if err != nil {
		return err
	}
	_, err = a.ensureExistingOrgBackfill(ctx, depts, members, users)
	return err
}

func newOrgPageReader(db *mongo.Database) *orgPageReader {
	return &orgPageReader{db.Collection("user"), db.Collection("org_department"), db.Collection("user_department_member"), db.Collection("org_employee_record")}
}

type orgDepartmentCounts struct {
	DeptID  string `bson:"_id" json:"deptID"`
	Members int64  `bson:"members" json:"members"`
	Leaders int64  `bson:"leaders" json:"leaders"`
}

type orgTreeMemberGroup struct {
	DeptIDs []string `bson:"_id" json:"deptIDs"`
	Count   int64    `bson:"count" json:"count"`
}

type orgUserPageQuery struct {
	Page                int64             `json:"page"`
	Search              string            `json:"search"`
	Scope               string            `json:"scope"`
	Department          string            `json:"department"`
	Include             []string          `json:"include"`
	Exclude             []string          `json:"exclude"`
	LeaderInclude       []string          `json:"leaderInclude"`
	LeaderExclude       []string          `json:"leaderExclude"`
	SearchDepartmentIDs []string          `json:"searchDepartmentIDs"`
	SearchDeptInclude   []string          `json:"searchDeptInclude"`
	SearchDeptExclude   []string          `json:"searchDeptExclude"`
	DraftTitles         map[string]string `json:"draftTitles"`
}

type orgUserPageRow struct {
	adminUserPayload
	Memberships []orgMemberPayload `json:"memberships"`
}

func findOrgPage[T any](ctx context.Context, coll *mongo.Collection, filter bson.M, opts *options.FindOptions) ([]T, error) {
	cursor, err := coll.Find(ctx, filter, opts)
	if err != nil {
		return nil, err
	}
	rows := make([]T, 0)
	err = cursor.All(ctx, &rows)
	return rows, err
}

func orgPageNumber(requested, total int64) int64 {
	last := (total + orgPageSize - 1) / orgPageSize
	return max(1, min(requested, last))
}

func userPagePayload(u *model.User, depts []string) adminUserPayload {
	return adminUserPayload{
		UserID: u.UserID, Account: u.Account, Nickname: u.Nickname, EmployeeNo: u.EmployeeNo,
		Email: u.Email, Phone: u.Phone, JobTitle: u.JobTitle, Signature: u.Signature,
		PrimaryDeptIDs: depts, InOrgDirectory: len(depts) > 0, Status: u.Status,
	}
}

func employeeRecordPayload(rec *model.OrgEmployeeRecord) orgEmployeeRecordPayload {
	return orgEmployeeRecordPayload{
		RecordID: rec.RecordID, OrgCode: rec.OrgCode, EmployeeNo: rec.EmployeeNo, UserID: rec.UserID,
		Account: rec.Account, Nickname: rec.Nickname, JobTitle: rec.JobTitle, DeptNames: rec.DeptNames,
		Status: rec.Status, JoinedAtMs: rec.JoinedAt, RemovedAtMs: rec.RemovedAt,
		RemovedReason: rec.RemovedReason, RemovedByAccount: rec.RemovedByAccount,
	}
}

func (a *ApiAdmin) GetOrgOverview(c *gin.Context) {
	var data gin.H
	err := a.withSettledOrgRead(c.Request.Context(), func() error {
		if a.orgReader == nil {
			return errs.ErrInternalServer.WrapMsg("organization reader unavailable")
		}
		var err error
		data, err = a.orgOverview(c.Request.Context())
		return err
	})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, data)
}

func (a *ApiAdmin) orgOverview(ctx context.Context) (gin.H, error) {
	depts, version, err := a.contactDB.ListDepartments(ctx)
	if err != nil {
		return nil, err
	}
	deptList := make([]orgDeptPayload, 0, len(depts))
	deptIDs := make([]string, 0, len(depts))
	for _, d := range depts {
		deptIDs = append(deptIDs, d.DeptID)
		deptList = append(deptList, orgDeptPayload{DeptID: d.DeptID, DeptCode: d.DeptCode, Name: d.Name, ParentID: d.ParentID,
			AncestorPath: d.AncestorPath, SortOrder: d.SortOrder, MemberVisibility: model.NormalizeDeptMemberVisibility(d.MemberVisibility), Version: d.Version})
	}
	counts, err := a.orgReader.members.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"dept_id": bson.M{"$in": deptIDs}}}},
		{{Key: "$facet", Value: bson.M{
			"direct": bson.A{bson.M{"$group": bson.M{"_id": "$dept_id", "members": bson.M{"$sum": 1},
				"leaders": bson.M{"$sum": bson.M{"$cond": bson.A{"$is_leader", 1, 0}}}}}},
			// Users with the same department assignments contribute to exactly the same ancestors,
			// even after reparenting in the draft. Only send their count to the console.
			"groups": bson.A{
				bson.M{"$sort": bson.M{"dept_id": 1}},
				bson.M{"$group": bson.M{"_id": "$user_id", "deptIDs": bson.M{"$push": "$dept_id"}}},
				bson.M{"$group": bson.M{"_id": "$deptIDs", "count": bson.M{"$sum": 1}}},
			},
		}}},
	})
	if err != nil {
		return nil, err
	}
	defer counts.Close(ctx)
	var summary struct {
		Direct []orgDepartmentCounts `bson:"direct"`
		Groups []orgTreeMemberGroup  `bson:"groups"`
	}
	if counts.Next(ctx) {
		if err := counts.Decode(&summary); err != nil {
			return nil, err
		}
	}
	if err := counts.Err(); err != nil {
		return nil, err
	}
	userCount, err := a.orgReader.users.CountDocuments(ctx, bson.M{"status": bson.M{"$ne": model.UserStatusDisabled}})
	if err != nil {
		return nil, err
	}
	orgUsers, err := a.orgReader.members.Distinct(ctx, "user_id", bson.M{"dept_id": bson.M{"$in": deptIDs}})
	if err != nil {
		return nil, err
	}
	orgUserCount, err := a.orgReader.users.CountDocuments(ctx, bson.M{"status": bson.M{"$ne": model.UserStatusDisabled}, "user_id": bson.M{"$in": orgUsers}})
	if err != nil {
		return nil, err
	}
	recordCount, err := a.orgReader.records.CountDocuments(ctx, bson.M{}, options.Count().SetHint("_id_"))
	if err != nil {
		return nil, err
	}
	var orgCode string
	if len(depts) > 0 {
		orgCode, err = a.contactDB.EnsureOrgCode(ctx)
		if err != nil {
			return nil, err
		}
	}
	visibility, err := a.contactDB.GetOrgMemberVisibility(ctx)
	if err != nil {
		return nil, err
	}
	details, err := a.contactDB.GetCrossDepartmentProfileDetails(ctx)
	if err != nil {
		return nil, err
	}
	treeCounts, err := a.contactDB.GetOrgTreeMemberCounts(ctx)
	if err != nil {
		return nil, err
	}
	return gin.H{"treeVersion": version, "orgCode": orgCode, "departments": deptList, "departmentCounts": summary.Direct, "treeMemberGroups": summary.Groups,
		"userCount": userCount, "orgUserCount": orgUserCount, "recordCount": recordCount, "memberVisibility": visibility,
		"crossDepartmentProfileDetails": details, "orgTreeMemberCounts": treeCounts}, nil
}

func (a *ApiAdmin) GetOrgMemberships(c *gin.Context) {
	ctx := c.Request.Context()
	var version int64
	var rows []orgMemberPayload
	err := a.withSettledOrgRead(ctx, func() error {
		depts, v, err := a.contactDB.ListDepartments(ctx)
		if err != nil {
			return err
		}
		links, err := a.contactDB.ListAllDepartmentMembers(ctx)
		if err != nil {
			return err
		}
		version = v
		deptIDs := make(map[string]bool, len(depts))
		for _, dept := range depts {
			deptIDs[dept.DeptID] = true
		}
		rows = make([]orgMemberPayload, 0, len(links))
		for _, m := range links {
			if deptIDs[m.DeptID] {
				rows = append(rows, orgMemberPayload{DeptID: m.DeptID, UserID: m.UserID, IsLeader: m.IsLeader, SortOrder: m.SortOrder})
			}
		}
		return nil
	})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"treeVersion": version, "members": rows})
}

func (r *orgPageReader) matchingUserIDs(ctx context.Context, memberFilter bson.M, include, exclude []string) ([]string, error) {
	values, err := r.members.Distinct(ctx, "user_id", memberFilter)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(values)+len(include))
	for _, value := range values {
		if id, ok := value.(string); ok {
			ids[id] = true
		}
	}
	for _, id := range include {
		ids[id] = true
	}
	for _, id := range exclude {
		delete(ids, id)
	}
	result := make([]string, 0, len(ids))
	for id := range ids {
		result = append(result, id)
	}
	return result, nil
}

func (r *orgPageReader) userPageFilter(ctx context.Context, req orgUserPageQuery) (bson.M, error) {
	filter := bson.M{"status": bson.M{"$ne": model.UserStatusDisabled}}
	if req.Department != "" || req.Scope == "in_org" || req.Scope == "external" || req.Scope == "candidates" {
		membershipFilter := bson.M{"dept_id": req.Department}
		if req.Department == "" {
			depts, err := r.departments.Distinct(ctx, "dept_id", bson.M{})
			if err != nil {
				return nil, err
			}
			membershipFilter["dept_id"] = bson.M{"$in": depts}
		}
		ids, err := r.matchingUserIDs(ctx, membershipFilter, req.Include, req.Exclude)
		if err != nil {
			return nil, err
		}
		op := "$in"
		if req.Scope == "external" || req.Scope == "candidates" {
			op = "$nin"
		}
		filter["user_id"] = bson.M{op: ids}
	}
	if search := strings.TrimSpace(req.Search); search != "" {
		search = truncateRunes(search, 100)
		term := primitive.Regex{Pattern: regexp.QuoteMeta(search), Options: "i"}
		matches := bson.A{bson.M{"account": term}, bson.M{"nickname": term}, bson.M{"employee_no": term}}
		if req.Scope != "candidates" {
			title := bson.M{"job_title": term}
			if len(req.DraftTitles) > 0 {
				edited := make([]string, 0, len(req.DraftTitles))
				matching := make([]string, 0)
				for id, name := range req.DraftTitles {
					edited = append(edited, id)
					if strings.Contains(strings.ToLower(name), strings.ToLower(search)) {
						matching = append(matching, id)
					}
				}
				title["user_id"] = bson.M{"$nin": edited}
				matches = append(matches, bson.M{"user_id": bson.M{"$in": matching}})
			}
			matches = append(matches, title)
		}
		if len(req.SearchDepartmentIDs) > 0 || len(req.SearchDeptInclude) > 0 {
			ids, err := r.matchingUserIDs(ctx, bson.M{"dept_id": bson.M{"$in": req.SearchDepartmentIDs}}, req.SearchDeptInclude, req.SearchDeptExclude)
			if err != nil {
				return nil, err
			}
			matches = append(matches, bson.M{"user_id": bson.M{"$in": ids}})
		}
		filter["$or"] = matches
	}
	return filter, nil
}

func (a *ApiAdmin) QueryOrgUsers(c *gin.Context) {
	var req orgUserPageQuery
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20)
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid user page query"))
		return
	}
	ctx := c.Request.Context()
	var rows []orgUserPageRow
	var page, total int64
	err := a.withSettledOrgRead(ctx, func() error {
		r := a.orgReader
		if r == nil {
			return errs.ErrInternalServer.WrapMsg("organization reader unavailable")
		}
		filter, err := r.userPageFilter(ctx, req)
		if err != nil {
			return err
		}
		total, err = r.users.CountDocuments(ctx, filter)
		if err != nil {
			return err
		}
		page = orgPageNumber(req.Page, total)
		users, err := r.findUserPage(ctx, req, filter, page)
		if err != nil {
			return err
		}
		ids := make([]string, 0, len(users))
		for _, u := range users {
			ids = append(ids, u.UserID)
		}
		links, err := findOrgPage[model.UserDepartmentMember](ctx, r.members, bson.M{"user_id": bson.M{"$in": ids}}, options.Find().SetSort(bson.D{{Key: "dept_id", Value: 1}}))
		if err != nil {
			return err
		}
		byUser := make(map[string][]orgMemberPayload, len(users))
		for _, m := range links {
			byUser[m.UserID] = append(byUser[m.UserID], orgMemberPayload{DeptID: m.DeptID, UserID: m.UserID, IsLeader: m.IsLeader, SortOrder: m.SortOrder})
		}
		rows = make([]orgUserPageRow, 0, len(users))
		for i := range users {
			u := &users[i]
			memberships := byUser[u.UserID]
			deptIDs := make([]string, 0, len(memberships))
			for _, m := range memberships {
				deptIDs = append(deptIDs, m.DeptID)
			}
			rows = append(rows, orgUserPageRow{adminUserPayload: userPagePayload(u, deptIDs), Memberships: memberships})
		}
		return nil
	})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"rows": rows, "page": page, "pageSize": orgPageSize, "total": total})
}

func (r *orgPageReader) findUserPage(ctx context.Context, req orgUserPageQuery, filter bson.M, page int64) ([]model.User, error) {
	projection := bson.M{"password": 0, "salt_value": 0, "search_tokens": 0}
	skip := (page - 1) * orgPageSize
	if req.Scope != "department" {
		return findOrgPage[model.User](ctx, r.users, filter, options.Find().
			SetSort(bson.D{{Key: "account", Value: 1}, {Key: "user_id", Value: 1}}).
			SetSkip(skip).SetLimit(orgPageSize).SetProjection(projection))
	}
	leaders, err := r.matchingUserIDs(ctx, bson.M{"dept_id": req.Department, "is_leader": true}, req.LeaderInclude, req.LeaderExclude)
	if err != nil {
		return nil, err
	}
	nickname := bson.M{"$ifNull": bson.A{"$nickname", ""}}
	cursor, err := r.users.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: filter}},
		{{Key: "$set", Value: bson.M{
			"leader":       bson.M{"$in": bson.A{"$user_id", leaders}},
			"display_name": bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{nickname, ""}}, "$account", nickname}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "leader", Value: -1}, {Key: "display_name", Value: 1}, {Key: "user_id", Value: 1}}}},
		{{Key: "$skip", Value: skip}},
		{{Key: "$limit", Value: orgPageSize}},
		{{Key: "$project", Value: projection}},
	}, options.Aggregate().SetCollation(&options.Collation{Locale: "zh"}))
	if err != nil {
		return nil, err
	}
	rows := make([]model.User, 0)
	err = cursor.All(ctx, &rows)
	return rows, err
}

func (a *ApiAdmin) GetOrgEmployeeRecords(c *gin.Context) {
	ctx := c.Request.Context()
	filter := bson.M{}
	if userID := c.Query("userID"); userID != "" {
		filter["user_id"] = userID
	}
	switch c.Query("status") {
	case "active":
		filter["status"] = model.OrgEmployeeStatusActive
	case "removed":
		filter["status"] = model.OrgEmployeeStatusRemoved
	}
	if search := strings.TrimSpace(c.Query("search")); search != "" {
		term := primitive.Regex{Pattern: regexp.QuoteMeta(truncateRunes(search, 100)), Options: "i"}
		filter["$or"] = bson.A{bson.M{"employee_no": term}, bson.M{"nickname": term}, bson.M{"account": term},
			bson.M{"job_title": term}, bson.M{"dept_names": term}, bson.M{"removed_reason": term}}
	}
	requested, _ := strconv.ParseInt(c.Query("page"), 10, 64)
	var rows []orgEmployeeRecordPayload
	var page, total int64
	err := a.withSettledOrgRead(ctx, func() error {
		if a.orgReader == nil {
			return errs.ErrInternalServer.WrapMsg("organization reader unavailable")
		}
		records := a.orgReader.records
		var err error
		total, err = records.CountDocuments(ctx, filter)
		if err != nil {
			return err
		}
		page = orgPageNumber(requested, total)
		result, err := findOrgPage[model.OrgEmployeeRecord](ctx, records, filter, options.Find().
			SetSort(bson.D{{Key: "updated_at", Value: -1}, {Key: "joined_at", Value: -1}, {Key: "record_id", Value: 1}}).
			SetSkip((page-1)*orgPageSize).SetLimit(orgPageSize))
		if err != nil {
			return err
		}
		rows = make([]orgEmployeeRecordPayload, 0, len(result))
		for i := range result {
			rows = append(rows, employeeRecordPayload(&result[i]))
		}
		return nil
	})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"rows": rows, "page": page, "pageSize": orgPageSize, "total": total})
}
