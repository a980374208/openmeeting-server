package user

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/contactrpc"
	"github.com/openimsdk/openmeeting-server/pkg/events"
	"github.com/openimsdk/tools/errs"
)

func (s *userServer) deptNameMap(ctx context.Context) map[string]string {
	depts, _, err := s.contactDB.ListDepartments(ctx)
	if err != nil {
		return nil
	}
	m := make(map[string]string, len(depts))
	for _, d := range depts {
		m[d.DeptID] = d.Name
	}
	return m
}

func toUserProfileDTO(u *model.User, deptNames map[string]string) contactrpc.UserProfileDTO {
	if u == nil {
		return contactrpc.UserProfileDTO{}
	}
	names := make([]string, 0, len(u.PrimaryDeptIDs))
	for _, id := range u.PrimaryDeptIDs {
		if name, ok := deptNames[id]; ok && name != "" {
			names = append(names, name)
		}
	}
	return contactrpc.UserProfileDTO{
		UserID:          u.UserID,
		Account:         u.Account,
		Nickname:        u.Nickname,
		EmployeeNo:      u.EmployeeNo,
		Email:           u.Email,
		Phone:           u.Phone,
		JobTitle:        u.JobTitle,
		Signature:       u.Signature,
		AvatarURL:       u.AvatarURL,
		PrimaryDeptIDs:  append([]string(nil), u.PrimaryDeptIDs...),
		DepartmentNames: names,
		InOrgDirectory:  len(u.PrimaryDeptIDs) > 0,
		Status:          u.Status,
		UpdatedAtMs:     u.UpdatedAt,
	}
}

func directoryIdentity(u *model.User) contactrpc.UserProfileDTO {
	return contactrpc.UserProfileDTO{UserID: u.UserID, Account: u.Account, Nickname: u.Nickname, AvatarURL: u.AvatarURL}
}

// A profile view belongs to the recipient of the DTO, including pushed events.
type profileView struct {
	viewer               string
	names                map[string]string
	own                  map[string]struct{}
	restricted, showWork bool
}

func (s *userServer) profileView(ctx context.Context, viewer string) (profileView, error) {
	v := profileView{viewer: strings.TrimSpace(viewer), names: map[string]string{}}
	depts, _, err := s.contactDB.ListDepartments(ctx)
	if err != nil {
		return v, err
	}
	for _, d := range depts {
		v.names[d.DeptID] = d.Name
	}
	hasOrg, all, own, err := s.resolveUserOrgVisibility(ctx, v.viewer, depts)
	if err != nil {
		return v, err
	}
	v.own, v.restricted = own, hasOrg && !all
	v.showWork, err = s.contactDB.GetCrossDepartmentProfileDetails(ctx)
	return v, err
}

func acceptedRelation(r *model.ContactRelation) bool {
	return r != nil && (r.SourceType == model.ContactSourcePersonalAdd || r.SourceType == model.ContactSourceOrgColleague)
}

func (v profileView) project(u *model.User, accepted, discovery bool, shared bool) contactrpc.UserProfileDTO {
	p := toUserProfileDTO(u, v.names)
	if u == nil || u.UserID == v.viewer || v.viewer == "" {
		return p
	}
	if v.restricted && !accepted {
		if shared {
			return orgScopedProfile(u, v.names, v.own)
		}
		limited := directoryIdentity(u)
		if v.showWork && !discovery {
			limited.EmployeeNo, limited.JobTitle = p.EmployeeNo, p.JobTitle
			limited.PrimaryDeptIDs, limited.DepartmentNames = p.PrimaryDeptIDs, p.DepartmentNames
		}
		return limited
	}
	if !shared && !v.showWork {
		p.EmployeeNo, p.JobTitle = "", ""
		p.PrimaryDeptIDs, p.DepartmentNames = nil, nil
	}
	return p
}

// Use authoritative member links for the shared-department exception. A profile
// can lag a directory update, so primary_dept_ids alone must not grant access.
func (v profileView) needsSharedCheck(accepted bool) bool {
	return len(v.own) > 0 && ((v.restricted && !accepted) || !v.showWork)
}

func (v profileView) projectWithDepts(u *model.User, links []*model.UserDepartmentMember, accepted, discovery bool) contactrpc.UserProfileDTO {
	shared := false
	if u != nil && u.UserID != v.viewer && v.needsSharedCheck(accepted) {
		for _, link := range links {
			if _, ok := v.own[link.DeptID]; ok {
				shared = true
				break
			}
		}
	}
	return v.project(u, accepted, discovery, shared)
}

func (s *userServer) preloadUserDepts(ctx context.Context, v profileView, userIDs []string) (map[string][]*model.UserDepartmentMember, error) {
	if len(userIDs) == 0 || len(v.own) == 0 {
		return nil, nil
	}
	dedup := make([]string, 0, len(userIDs))
	seen := make(map[string]struct{}, len(userIDs))
	for _, id := range userIDs {
		if id == "" || id == v.viewer {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		dedup = append(dedup, id)
	}
	if len(dedup) == 0 {
		return nil, nil
	}
	return s.contactDB.ListUsersDepartments(ctx, dedup)
}

func (s *userServer) visibleProfile(ctx context.Context, v profileView, u *model.User, accepted, discovery bool) (contactrpc.UserProfileDTO, error) {
	if u != nil && u.UserID != v.viewer && v.needsSharedCheck(accepted) {
		links, err := s.contactDB.ListUserDepartments(ctx, u.UserID)
		if err != nil {
			return contactrpc.UserProfileDTO{}, err
		}
		return v.projectWithDepts(u, links, accepted, discovery), nil
	}
	return v.project(u, accepted, discovery, false), nil
}

func toRelationDTO(rel *model.ContactRelation, profile *contactrpc.UserProfileDTO) contactrpc.ContactRelationDTO {
	if rel == nil {
		return contactrpc.ContactRelationDTO{}
	}
	return contactrpc.ContactRelationDTO{
		OwnerUserID:  rel.OwnerUserID,
		TargetUserID: rel.TargetUserID,
		Remark:       rel.Remark,
		IsFavorite:   rel.IsFavorite,
		IsBlocked:    rel.IsBlocked,
		GroupIDs:     append([]string(nil), rel.GroupIDs...),
		SourceType:   rel.SourceType,
		CreatedAtMs:  rel.CreatedAt,
		UpdatedAtMs:  rel.UpdatedAt,
		Profile:      profile,
	}
}

func (s *userServer) GetUserProfile(ctx context.Context, req *contactrpc.GetUserProfileReq) (*contactrpc.GetUserProfileResp, error) {
	targetID := strings.TrimSpace(req.TargetUserID)
	if targetID == "" {
		targetID = strings.TrimSpace(req.OperatorUserID)
	}
	if targetID == "" {
		return nil, errs.ErrArgs.WrapMsg("targetUserID is required")
	}
	users, err := s.userStorageHandler.FindByUserIDs(ctx, []string{targetID})
	if err != nil {
		return nil, err
	}
	if len(users) == 0 {
		return nil, servererrs.ErrUserIDNotFound.WrapMsg("user not found")
	}
	resp := &contactrpc.GetUserProfileResp{}
	operatorID := strings.TrimSpace(req.OperatorUserID)
	if operatorID == "" || operatorID == targetID {
		resp.Profile = toUserProfileDTO(users[0], s.deptNameMap(ctx))
	}
	if operatorID != "" && operatorID == targetID {
		// Only the user themselves can inspect their own historical employee numbers & org removal reasons.
		if recs, err := s.contactDB.ListUserEmployeeRecords(ctx, targetID); err == nil && len(recs) > 0 {
			history := make([]contactrpc.OrgEmployeeRecordDTO, 0, len(recs))
			for _, rec := range recs {
				history = append(history, contactrpc.OrgEmployeeRecordDTO{
					RecordID:      rec.RecordID,
					OrgCode:       rec.OrgCode,
					EmployeeNo:    rec.EmployeeNo,
					JobTitle:      rec.JobTitle,
					DeptNames:     append([]string(nil), rec.DeptNames...),
					Status:        rec.Status,
					JoinedAtMs:    rec.JoinedAt,
					RemovedAtMs:   rec.RemovedAt,
					RemovedReason: rec.RemovedReason,
				})
			}
			resp.OrgHistory = history
		}
	} else if operatorID != "" && operatorID != targetID {
		rel, err := s.contactDB.GetRelation(ctx, operatorID, targetID)
		if err != nil && !errs.ErrRecordNotFound.Is(err) {
			return nil, err
		}
		if rel != nil {
			dto := toRelationDTO(rel, nil)
			resp.Relation = &dto
		}
		view, err := s.profileView(ctx, operatorID)
		if err != nil {
			return nil, err
		}
		resp.Profile, err = s.visibleProfile(ctx, view, users[0], acceptedRelation(rel), false)
		if err != nil {
			return nil, err
		}
	}
	return resp, nil
}

func (s *userServer) UpdateUserProfile(ctx context.Context, req *contactrpc.UpdateUserProfileReq) (*contactrpc.UpdateUserProfileResp, error) {
	userID := strings.TrimSpace(req.UserID)
	if userID == "" {
		return nil, errs.ErrArgs.WrapMsg("userID is required")
	}
	users, err := s.userStorageHandler.FindByUserIDs(ctx, []string{userID})
	if err != nil {
		return nil, err
	}
	if len(users) == 0 {
		return nil, servererrs.ErrUserIDNotFound.WrapMsg("user not found")
	}
	u := users[0]
	update := make(map[string]any)
	if req.Nickname != nil {
		nick := strings.TrimSpace(*req.Nickname)
		if nick == "" || len([]rune(nick)) > 64 {
			return nil, errs.ErrArgs.WrapMsg("nickname must be 1..64 characters")
		}
		u.Nickname = nick
		update["nickname"] = nick
	}
	if req.Signature != nil {
		sig := strings.TrimSpace(*req.Signature)
		if len([]rune(sig)) > 128 {
			sig = string([]rune(sig)[:128])
		}
		u.Signature = sig
		update["signature"] = sig
	}
	if req.Email != nil {
		email := strings.TrimSpace(*req.Email)
		if len([]rune(email)) > 128 {
			return nil, errs.ErrArgs.WrapMsg("email must be at most 128 characters")
		}
		u.Email = email
		update["email"] = email
	}
	if req.Phone != nil {
		phone := strings.TrimSpace(*req.Phone)
		if len([]rune(phone)) > 32 {
			return nil, errs.ErrArgs.WrapMsg("phone must be at most 32 characters")
		}
		u.Phone = phone
		update["phone"] = phone
	}
	deptNames := s.deptNameMap(ctx)
	if len(update) > 0 {
		var extraDeptNames []string
		for _, id := range u.PrimaryDeptIDs {
			if name := deptNames[id]; name != "" {
				extraDeptNames = append(extraDeptNames, name)
			}
		}
		u.SearchTokens = model.BuildSearchTokens(u, extraDeptNames...)
		update["search_tokens"] = u.SearchTokens
		if err := s.userStorageHandler.UpdateProfile(ctx, u.UserID, u.Account, update); err != nil {
			return nil, err
		}
		if req.Nickname != nil && len(u.PrimaryDeptIDs) > 0 {
			_ = s.contactDB.UpdateActiveEmployeeRecord(ctx, u.UserID, u.Nickname, u.JobTitle, extraDeptNames)
		}
	}
	return &contactrpc.UpdateUserProfileResp{
		Profile: toUserProfileDTO(u, deptNames),
	}, nil
}

func (s *userServer) SearchDirectory(ctx context.Context, req *contactrpc.SearchDirectoryReq) (*contactrpc.SearchDirectoryResp, error) {
	keyword := strings.TrimSpace(req.Keyword)
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope == "" {
		scope = "all"
	}
	if scope != "all" && scope != "org" && scope != "contacts" && scope != "exact" {
		return nil, errs.ErrArgs.WrapMsg("invalid directory scope")
	}
	view, err := s.profileView(ctx, req.OperatorUserID)
	if err != nil {
		return nil, err
	}
	restricted, ownDeptSet := view.restricted, view.own
	acceptedSet := map[string]struct{}{}
	profile := func(u *model.User) (contactrpc.UserProfileDTO, error) {
		_, isAccepted := acceptedSet[u.UserID]
		accepted := scope == "contacts" || ((scope == "all" || scope == "exact") && isAccepted)
		return s.visibleProfile(ctx, view, u, accepted, true)
	}

	// Exact account / employeeNo / email lookup allows discovering external accounts to send contact requests.
	if scope == "exact" {
		if keyword == "" {
			return &contactrpc.SearchDirectoryResp{Users: []contactrpc.UserProfileDTO{}}, nil
		}
		u, err := s.userStorageHandler.TakeByExactIdentifier(ctx, keyword)
		if err != nil {
			if errs.ErrRecordNotFound.Is(err) {
				return &contactrpc.SearchDirectoryResp{Users: []contactrpc.UserProfileDTO{}}, nil
			}
			return nil, err
		}
		if view.restricted && u.UserID != view.viewer && view.viewer != "" {
			rel, err := s.contactDB.GetRelation(ctx, view.viewer, u.UserID)
			if err != nil && !errs.ErrRecordNotFound.Is(err) {
				return nil, err
			}
			if acceptedRelation(rel) {
				acceptedSet[u.UserID] = struct{}{}
			}
		}
		match, err := profile(u)
		if err != nil {
			return nil, err
		}
		return &contactrpc.SearchDirectoryResp{
			Total: 1,
			Users: []contactrpc.UserProfileDTO{match},
		}, nil
	}

	var restrictIDs []string
	if scope == "contacts" {
		rels, err := s.contactDB.ListRelations(ctx, req.OperatorUserID, 0)
		if err != nil {
			return nil, err
		}
		restrictIDs = make([]string, 0, len(rels))
		for _, r := range rels {
			if !r.IsBlocked && acceptedRelation(r) {
				restrictIDs = append(restrictIDs, r.TargetUserID)
			}
		}
	} else if restricted {
		reqDept := strings.TrimSpace(req.DeptID)
		if reqDept != "" {
			if _, ok := ownDeptSet[reqDept]; !ok {
				return &contactrpc.SearchDirectoryResp{Users: []contactrpc.UserProfileDTO{}}, nil
			}
		}
		allowedSet := map[string]struct{}{view.viewer: {}}
		for ownDeptID := range ownDeptSet {
			for offset := int64(0); ; {
				members, total, err := s.contactDB.ListDepartmentMembers(ctx, ownDeptID, offset, 200)
				if err != nil {
					return nil, err
				}
				for _, member := range members {
					allowedSet[member.UserID] = struct{}{}
				}
				offset += int64(len(members))
				if offset >= total || len(members) == 0 {
					break
				}
			}
		}
		if scope == "all" && reqDept == "" && view.viewer != "" {
			rels, err := s.contactDB.ListRelations(ctx, view.viewer, 0)
			if err != nil {
				return nil, err
			}
			for _, r := range rels {
				if acceptedRelation(r) && strings.TrimSpace(r.TargetUserID) != "" {
					acceptedSet[r.TargetUserID] = struct{}{}
					if !r.IsBlocked {
						allowedSet[r.TargetUserID] = struct{}{}
					}
				}
			}
		}
		restrictIDs = make([]string, 0, len(allowedSet))
		for id := range allowedSet {
			restrictIDs = append(restrictIDs, id)
		}
	}

	users, total, err := s.userStorageHandler.SearchByPrefix(ctx, keyword, strings.TrimSpace(req.DeptID), restrictIDs, req.Offset, req.Limit)
	if err != nil {
		return nil, err
	}
	needDeptIDs := make([]string, 0, len(users))
	for _, u := range users {
		_, isAccepted := acceptedSet[u.UserID]
		accepted := scope == "contacts" || ((scope == "all" || scope == "exact") && isAccepted)
		if view.needsSharedCheck(accepted) {
			needDeptIDs = append(needDeptIDs, u.UserID)
		}
	}
	deptMap, err := s.preloadUserDepts(ctx, view, needDeptIDs)
	if err != nil {
		return nil, err
	}
	out := make([]contactrpc.UserProfileDTO, 0, len(users))
	seen := make(map[string]struct{}, len(users))
	for _, u := range users {
		seen[u.UserID] = struct{}{}
		_, isAccepted := acceptedSet[u.UserID]
		accepted := scope == "contacts" || ((scope == "all" || scope == "exact") && isAccepted)
		out = append(out, view.projectWithDepts(u, deptMap[u.UserID], accepted, true))
	}
	// If scope=="all" and keyword looks like an exact identifier not yet matched, append exact lookup.
	if scope == "all" && keyword != "" && req.DeptID == "" && req.Offset == 0 {
		if exact, err := s.userStorageHandler.TakeByExactIdentifier(ctx, keyword); err == nil && exact != nil {
			if _, ok := seen[exact.UserID]; !ok {
				match, err := profile(exact)
				if err != nil {
					return nil, err
				}
				out = append(out, match)
				total++
			}
		}
	}
	return &contactrpc.SearchDirectoryResp{
		Total: total,
		Users: out,
	}, nil
}

func orgScopedProfile(u *model.User, deptNames map[string]string, ownDeptSet map[string]struct{}) contactrpc.UserProfileDTO {
	profile := *u
	profile.PrimaryDeptIDs = nil
	for _, id := range u.PrimaryDeptIDs {
		if _, ok := ownDeptSet[id]; ok {
			profile.PrimaryDeptIDs = append(profile.PrimaryDeptIDs, id)
		}
	}
	return toUserProfileDTO(&profile, deptNames)
}

func (s *userServer) resolveUserOrgVisibility(
	ctx context.Context,
	userID string,
	depts []*model.OrgDepartment,
) (hasOrg bool, canViewAll bool, ownDeptSet map[string]struct{}, err error) {
	userID = strings.TrimSpace(userID)
	if userID == "" || len(depts) == 0 {
		return false, false, nil, nil
	}
	members, err := s.contactDB.ListUserDepartments(ctx, userID)
	if err != nil {
		return false, false, nil, err
	}
	if len(members) == 0 {
		return false, false, nil, nil
	}
	orgDefault, err := s.contactDB.GetOrgMemberVisibility(ctx)
	if err != nil {
		return false, false, nil, err
	}
	orgDefault = model.NormalizeOrgMemberVisibility(orgDefault)

	deptByID := make(map[string]*model.OrgDepartment, len(depts))
	for _, d := range depts {
		deptByID[d.DeptID] = d
	}
	ownDeptSet = make(map[string]struct{}, len(members))
	returnRestricted := false
	for _, m := range members {
		d, ok := deptByID[m.DeptID]
		if !ok {
			continue
		}
		ownDeptSet[d.DeptID] = struct{}{}
		visibility := orgDefault
		for current, remaining := d, len(deptByID); current != nil && remaining > 0; remaining-- {
			if override := model.NormalizeDeptMemberVisibility(current.MemberVisibility); override != model.OrgMemberVisibilityInherit {
				visibility = override
				break
			}
			current = deptByID[current.ParentID]
		}
		if visibility == model.OrgMemberVisibilityOwnDept {
			returnRestricted = true
		}
	}
	return len(ownDeptSet) > 0, !returnRestricted && len(ownDeptSet) > 0, ownDeptSet, nil
}

func (s *userServer) GetOrgTree(ctx context.Context, req *contactrpc.GetOrgTreeReq) (*contactrpc.GetOrgTreeResp, error) {
	depts, version, err := s.contactDB.ListDepartments(ctx)
	if err != nil {
		return nil, err
	}
	if len(depts) == 0 {
		return &contactrpc.GetOrgTreeResp{
			TreeVersion:      version,
			NotModified:      false,
			MemberVisibility: model.OrgMemberVisibilityAll,
			Departments:      []contactrpc.OrgDepartmentDTO{},
		}, nil
	}
	effectiveVisibility := model.OrgMemberVisibilityAll
	var visibleDeptIDs, countableDeptIDs map[string]struct{}
	if strings.TrimSpace(req.OperatorUserID) != "" {
		hasOrg, canViewAll, ownDeptSet, err := s.resolveUserOrgVisibility(ctx, req.OperatorUserID, depts)
		if err != nil {
			return nil, err
		}
		if !hasOrg {
			return &contactrpc.GetOrgTreeResp{
				TreeVersion: version,
				NotModified: false,
				Departments: []contactrpc.OrgDepartmentDTO{},
			}, nil
		}
		if !canViewAll {
			effectiveVisibility = model.OrgMemberVisibilityOwnDept
			countableDeptIDs = ownDeptSet
			parents := make(map[string]string, len(depts))
			for _, dept := range depts {
				parents[dept.DeptID] = dept.ParentID
			}
			visibleDeptIDs = make(map[string]struct{})
			for id := range ownDeptSet {
				for current := id; current != ""; current = parents[current] {
					if _, seen := visibleDeptIDs[current]; seen {
						break
					}
					visibleDeptIDs[current] = struct{}{}
				}
			}
		}
	}
	// Restricted responses must replace cached full trees even if the version is unchanged.
	if visibleDeptIDs == nil && req.ClientVersion > 0 && req.ClientVersion == version {
		return &contactrpc.GetOrgTreeResp{
			TreeVersion:      version,
			NotModified:      true,
			MemberVisibility: effectiveVisibility,
			Departments:      []contactrpc.OrgDepartmentDTO{},
		}, nil
	}
	out := make([]contactrpc.OrgDepartmentDTO, 0, len(depts))
	for _, d := range depts {
		if visibleDeptIDs != nil {
			if _, visible := visibleDeptIDs[d.DeptID]; !visible {
				continue
			}
		}
		out = append(out, contactrpc.OrgDepartmentDTO{
			DeptID:           d.DeptID,
			DeptCode:         d.DeptCode,
			ParentID:         d.ParentID,
			Name:             d.Name,
			AncestorPath:     d.AncestorPath,
			SortOrder:        d.SortOrder,
			MemberVisibility: model.NormalizeDeptMemberVisibility(d.MemberVisibility),
			Version:          d.Version,
		})
	}
	showMemberCounts, err := s.contactDB.GetOrgTreeMemberCounts(ctx)
	if err != nil {
		return nil, err
	}
	if showMemberCounts {
		members, err := s.contactDB.ListAllDepartmentMembers(ctx)
		if err != nil {
			return nil, err
		}
		setDescendantMemberCounts(out, members, countableDeptIDs)
	}
	return &contactrpc.GetOrgTreeResp{
		TreeVersion:      version,
		NotModified:      false,
		MemberVisibility: effectiveVisibility,
		Departments:      out,
	}, nil
}

// Count unique users in visible descendants only. An ancestor may be visible
// for navigation while its own membership remains restricted.
func setDescendantMemberCounts(depts []contactrpc.OrgDepartmentDTO, members []*model.UserDepartmentMember, countableDeptIDs map[string]struct{}) {
	parents := make(map[string]string, len(depts))
	usersByAncestor := make(map[string]map[string]struct{})
	for _, dept := range depts {
		parents[dept.DeptID] = dept.ParentID
	}
	for _, dept := range depts {
		if _, exists := parents[dept.ParentID]; exists {
			usersByAncestor[dept.ParentID] = make(map[string]struct{})
		}
	}
	for _, member := range members {
		if countableDeptIDs != nil {
			if _, allowed := countableDeptIDs[member.DeptID]; !allowed {
				continue
			}
		}
		for ancestor, remaining := parents[member.DeptID], len(parents); ancestor != "" && remaining > 0; remaining-- {
			if users := usersByAncestor[ancestor]; users != nil && member.UserID != "" {
				users[member.UserID] = struct{}{}
			}
			ancestor = parents[ancestor]
		}
	}
	for i := range depts {
		if users, hasChildren := usersByAncestor[depts[i].DeptID]; hasChildren || depts[i].ParentID == "" {
			count := len(users)
			depts[i].DescendantMemberCount = &count
		}
	}
}

func (s *userServer) GetDeptMembers(ctx context.Context, req *contactrpc.GetDeptMembersReq) (*contactrpc.GetDeptMembersResp, error) {
	deptID := strings.TrimSpace(req.DeptID)
	if deptID == "" {
		return nil, errs.ErrArgs.WrapMsg("deptID is required")
	}
	view, err := s.profileView(ctx, req.OperatorUserID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.OperatorUserID) != "" {
		if len(view.own) == 0 {
			return &contactrpc.GetDeptMembersResp{
				DeptID:  deptID,
				Total:   0,
				Members: []contactrpc.DeptMemberDTO{},
			}, nil
		}
		if view.restricted {
			if _, ok := view.own[deptID]; !ok {
				return &contactrpc.GetDeptMembersResp{
					DeptID:     deptID,
					Total:      0,
					Members:    []contactrpc.DeptMemberDTO{},
					Restricted: true,
				}, nil
			}
		}
	}
	members, total, err := s.contactDB.ListDepartmentMembers(ctx, deptID, req.Offset, req.Limit)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(members))
	for _, m := range members {
		ids = append(ids, m.UserID)
	}
	users, err := s.userStorageHandler.FindByUserIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	userMap := make(map[string]*model.User, len(users))
	for _, u := range users {
		userMap[u.UserID] = u
	}
	_, shared := view.own[deptID]
	var deptMap map[string][]*model.UserDepartmentMember
	if !shared && !view.showWork && len(view.own) > 0 {
		// Colleagues listed in another department may also share one with the viewer.
		deptMap, err = s.preloadUserDepts(ctx, view, ids)
		if err != nil {
			return nil, err
		}
	}
	out := make([]contactrpc.DeptMemberDTO, 0, len(members))
	for _, m := range members {
		u := userMap[m.UserID]
		if u == nil || u.Status == model.UserStatusDisabled {
			continue
		}
		var profile contactrpc.UserProfileDTO
		if !shared && !view.showWork && len(view.own) > 0 {
			profile = view.projectWithDepts(u, deptMap[u.UserID], false, true)
		} else {
			profile = view.project(u, false, true, shared)
		}
		out = append(out, contactrpc.DeptMemberDTO{
			DeptID:    m.DeptID,
			IsLeader:  m.IsLeader,
			SortOrder: m.SortOrder,
			Profile:   profile,
		})
	}
	return &contactrpc.GetDeptMembersResp{
		DeptID:  deptID,
		Total:   total,
		Members: out,
	}, nil
}

func (s *userServer) SyncContactSnapshot(ctx context.Context, req *contactrpc.SyncContactSnapshotReq) (*contactrpc.SyncContactSnapshotResp, error) {
	userID := strings.TrimSpace(req.UserID)
	if userID == "" {
		return nil, errs.ErrArgs.WrapMsg("userID is required")
	}
	rels, err := s.contactDB.ListRelations(ctx, userID, req.UpdatedAfterMs)
	if err != nil {
		return nil, err
	}
	groups, err := s.contactDB.ListGroups(ctx, userID)
	if err != nil {
		return nil, err
	}
	reqs, err := s.contactDB.ListRequests(ctx, userID, 100)
	if err != nil {
		return nil, err
	}
	var pendingCount int64
	for _, r := range reqs {
		if r.ToUserID == userID && (r.Status == model.ContactRequestPending || r.Status == model.ContactRequestAccepting) {
			pendingCount++
		}
	}

	targetIDs := make([]string, 0, len(rels))
	for _, r := range rels {
		targetIDs = append(targetIDs, r.TargetUserID)
	}
	users, err := s.userStorageHandler.FindByUserIDs(ctx, targetIDs)
	if err != nil {
		return nil, err
	}
	userMap := make(map[string]*model.User, len(users))
	for _, u := range users {
		userMap[u.UserID] = u
	}
	view, err := s.profileView(ctx, userID)
	if err != nil {
		return nil, err
	}
	needDeptIDs := make([]string, 0, len(rels))
	for _, r := range rels {
		if u := userMap[r.TargetUserID]; u != nil && view.needsSharedCheck(acceptedRelation(r)) {
			needDeptIDs = append(needDeptIDs, u.UserID)
		}
	}
	deptMap, err := s.preloadUserDepts(ctx, view, needDeptIDs)
	if err != nil {
		return nil, err
	}
	contactDTOs := make([]contactrpc.ContactRelationDTO, 0, len(rels))
	for _, r := range rels {
		var prof *contactrpc.UserProfileDTO
		if u := userMap[r.TargetUserID]; u != nil {
			p := view.projectWithDepts(u, deptMap[u.UserID], acceptedRelation(r), false)
			prof = &p
		}
		contactDTOs = append(contactDTOs, toRelationDTO(r, prof))
	}
	groupDTOs := make([]contactrpc.ContactGroupDTO, 0, len(groups))
	for _, g := range groups {
		groupDTOs = append(groupDTOs, contactrpc.ContactGroupDTO{
			GroupID:     g.GroupID,
			Name:        g.Name,
			SortOrder:   g.SortOrder,
			UpdatedAtMs: g.UpdatedAt,
		})
	}
	return &contactrpc.SyncContactSnapshotResp{
		ServerTimeMs: time.Now().UnixMilli(),
		Contacts:     contactDTOs,
		Groups:       groupDTOs,
		PendingCount: pendingCount,
	}, nil
}

func (s *userServer) UpsertContactRelation(ctx context.Context, req *contactrpc.UpsertContactRelationReq) (*contactrpc.UpsertContactRelationResp, error) {
	ownerID := strings.TrimSpace(req.OwnerUserID)
	targetID := strings.TrimSpace(req.TargetUserID)
	if ownerID == "" || targetID == "" || ownerID == targetID {
		return nil, errs.ErrArgs.WrapMsg("invalid ownerUserID or targetUserID")
	}
	targetUsers, err := s.userStorageHandler.FindByUserIDs(ctx, []string{targetID})
	if err != nil {
		return nil, err
	}
	if len(targetUsers) == 0 {
		return nil, servererrs.ErrUserIDNotFound.WrapMsg("target user not found")
	}

	existing, err := s.contactDB.GetRelation(ctx, ownerID, targetID)
	if err != nil && !errs.ErrRecordNotFound.Is(err) {
		return nil, err
	}
	rel := existing
	if rel == nil {
		if req.IsBlocked == nil || !*req.IsBlocked ||
			(req.IsFavorite != nil && *req.IsFavorite) ||
			(req.Remark != nil && strings.TrimSpace(*req.Remark) != "") ||
			(req.HasGroupIDs && len(req.GroupIDs) > 0) {
			return nil, servererrs.ErrContactNotFound.WrapMsg("an accepted contact request is required")
		}
		rel = &model.ContactRelation{
			OwnerUserID: ownerID, TargetUserID: targetID,
			SourceType: model.ContactSourceBlockOnly, GroupIDs: []string{},
		}
	} else if rel.SourceType == model.ContactSourceBlockOnly {
		if req.IsBlocked != nil && !*req.IsBlocked {
			_, err := s.RemoveContactRelation(ctx, &contactrpc.RemoveContactRelationReq{OwnerUserID: ownerID, TargetUserID: targetID})
			return &contactrpc.UpsertContactRelationResp{}, err
		}
		if req.IsBlocked == nil ||
			(req.IsFavorite != nil && *req.IsFavorite) ||
			(req.Remark != nil && strings.TrimSpace(*req.Remark) != "") ||
			(req.HasGroupIDs && len(req.GroupIDs) > 0) {
			return nil, servererrs.ErrContactNotFound.WrapMsg("an accepted contact request is required")
		}
	}
	if req.Remark != nil {
		remark := strings.TrimSpace(*req.Remark)
		if len([]rune(remark)) > 64 {
			remark = string([]rune(remark)[:64])
		}
		rel.Remark = remark
	}
	if req.IsFavorite != nil {
		rel.IsFavorite = *req.IsFavorite
	}
	if req.IsBlocked != nil {
		rel.IsBlocked = *req.IsBlocked
	}
	if req.HasGroupIDs {
		rel.GroupIDs = append([]string(nil), req.GroupIDs...)
	}
	view, err := s.profileView(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	prof, err := s.visibleProfile(ctx, view, targetUsers[0], acceptedRelation(rel), false)
	if err != nil {
		return nil, err
	}
	if err := s.contactDB.UpsertRelation(ctx, rel); err != nil {
		return nil, err
	}
	dto := toRelationDTO(rel, &prof)
	if s.eventHub != nil {
		_, _ = s.eventHub.PublishDurableEvent(ctx, ownerID, events.TypeContactRelationUpdated, dto)
	}
	return &contactrpc.UpsertContactRelationResp{Relation: dto}, nil
}

func (s *userServer) RemoveContactRelation(ctx context.Context, req *contactrpc.RemoveContactRelationReq) (*contactrpc.RemoveContactRelationResp, error) {
	ownerID := strings.TrimSpace(req.OwnerUserID)
	targetID := strings.TrimSpace(req.TargetUserID)
	if ownerID == "" || targetID == "" {
		return nil, errs.ErrArgs.WrapMsg("ownerUserID and targetUserID are required")
	}
	if err := s.contactDB.RemoveRelation(ctx, ownerID, targetID); err != nil {
		return nil, err
	}
	if s.eventHub != nil {
		_, _ = s.eventHub.PublishDurableEvent(ctx, ownerID, events.TypeContactRelationUpdated, map[string]any{
			"ownerUserID":  ownerID,
			"targetUserID": targetID,
			"removed":      true,
		})
	}
	return &contactrpc.RemoveContactRelationResp{Removed: true}, nil
}

func (s *userServer) ManageContactGroup(ctx context.Context, req *contactrpc.ManageContactGroupReq) (*contactrpc.ManageContactGroupResp, error) {
	ownerID := strings.TrimSpace(req.OwnerUserID)
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if ownerID == "" {
		return nil, errs.ErrArgs.WrapMsg("ownerUserID is required")
	}
	var affected *contactrpc.ContactGroupDTO
	switch action {
	case "create":
		name := strings.TrimSpace(req.Name)
		if name == "" || len([]rune(name)) > 32 {
			return nil, errs.ErrArgs.WrapMsg("group name must be 1..32 characters")
		}
		g := &model.ContactGroup{
			GroupID:     "grp_" + uuid.New().String()[:12],
			OwnerUserID: ownerID,
			Name:        name,
			SortOrder:   req.SortOrder,
		}
		if err := s.contactDB.UpsertGroup(ctx, g); err != nil {
			return nil, err
		}
		affected = &contactrpc.ContactGroupDTO{GroupID: g.GroupID, Name: g.Name, SortOrder: g.SortOrder, UpdatedAtMs: g.UpdatedAt}
	case "rename", "reorder":
		groupID := strings.TrimSpace(req.GroupID)
		name := strings.TrimSpace(req.Name)
		if groupID == "" || name == "" {
			return nil, errs.ErrArgs.WrapMsg("groupID and name are required")
		}
		g := &model.ContactGroup{
			GroupID:     groupID,
			OwnerUserID: ownerID,
			Name:        name,
			SortOrder:   req.SortOrder,
		}
		if err := s.contactDB.UpsertGroup(ctx, g); err != nil {
			return nil, err
		}
		affected = &contactrpc.ContactGroupDTO{GroupID: g.GroupID, Name: g.Name, SortOrder: g.SortOrder, UpdatedAtMs: g.UpdatedAt}
	case "delete":
		groupID := strings.TrimSpace(req.GroupID)
		if groupID == "" {
			return nil, errs.ErrArgs.WrapMsg("groupID is required")
		}
		if err := s.contactDB.DeleteGroup(ctx, ownerID, groupID); err != nil {
			return nil, err
		}
	default:
		return nil, errs.ErrArgs.WrapMsg("unsupported action: " + action)
	}

	groups, err := s.contactDB.ListGroups(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	out := make([]contactrpc.ContactGroupDTO, 0, len(groups))
	for _, g := range groups {
		out = append(out, contactrpc.ContactGroupDTO{
			GroupID:     g.GroupID,
			Name:        g.Name,
			SortOrder:   g.SortOrder,
			UpdatedAtMs: g.UpdatedAt,
		})
	}
	return &contactrpc.ManageContactGroupResp{Group: affected, Groups: out}, nil
}

func (s *userServer) SendContactRequest(ctx context.Context, req *contactrpc.SendContactRequestReq) (*contactrpc.SendContactRequestResp, error) {
	fromID := strings.TrimSpace(req.FromUserID)
	toID := strings.TrimSpace(req.ToUserID)
	if fromID == "" || toID == "" || fromID == toID {
		return nil, errs.ErrArgs.WrapMsg("invalid fromUserID or toUserID")
	}
	users, err := s.userStorageHandler.FindByUserIDs(ctx, []string{fromID, toID})
	if err != nil {
		return nil, err
	}
	userMap := make(map[string]*model.User, len(users))
	for _, u := range users {
		userMap[u.UserID] = u
	}
	if userMap[toID] == nil {
		return nil, servererrs.ErrUserIDNotFound.WrapMsg("target user not found")
	}
	blocked, err := s.contactDB.IsBlocked(ctx, toID, fromID)
	if err != nil {
		return nil, err
	}
	if blocked {
		return nil, servererrs.ErrContactBlocked.WrapMsg("cannot send contact request")
	}
	sender, err := s.profileView(ctx, fromID)
	if err != nil {
		return nil, err
	}
	senderProfiles, err := s.contactProfiles(ctx, sender, userMap, false)
	if err != nil {
		return nil, err
	}
	if pending, err := s.contactDB.FindPendingRequest(ctx, fromID, toID); err != nil {
		return nil, err
	} else if pending != nil {
		dto := s.buildRequestDTO(pending, senderProfiles)
		return &contactrpc.SendContactRequestResp{Request: &dto}, nil
	}

	greeting := strings.TrimSpace(req.Greeting)
	if len([]rune(greeting)) > 120 {
		greeting = string([]rune(greeting)[:120])
	}
	record := &model.ContactRequest{
		RequestID:  "creq_" + uuid.New().String()[:12],
		FromUserID: fromID,
		ToUserID:   toID,
		Greeting:   greeting,
		Status:     model.ContactRequestPending,
		CreatedAt:  time.Now().UnixMilli(),
	}
	recipient, err := s.profileView(ctx, toID)
	if err != nil {
		return nil, err
	}
	recipientProfiles, err := s.contactProfiles(ctx, recipient, userMap, false)
	if err != nil {
		return nil, err
	}
	if err := s.contactDB.CreateRequest(ctx, record); err != nil {
		return nil, err
	}
	dto := s.buildRequestDTO(record, senderProfiles)
	if s.eventHub != nil {
		_, _ = s.eventHub.PublishDurableEvent(ctx, toID, events.TypeContactRequestReceived, s.buildRequestDTO(record, recipientProfiles))
	}
	return &contactrpc.SendContactRequestResp{Request: &dto}, nil
}

func (s *userServer) HandleContactRequest(ctx context.Context, req *contactrpc.HandleContactRequestReq) (*contactrpc.HandleContactRequestResp, error) {
	opID := strings.TrimSpace(req.OperatorUserID)
	reqID := strings.TrimSpace(req.RequestID)
	if opID == "" || reqID == "" {
		return nil, errs.ErrArgs.WrapMsg("operatorUserID and requestID are required")
	}
	record, err := s.contactDB.GetRequest(ctx, reqID)
	if err != nil {
		if errs.ErrRecordNotFound.Is(err) {
			return nil, servererrs.ErrContactRequestNotFound.WrapMsg("contact request not found")
		}
		return nil, err
	}
	if record.ToUserID != opID {
		return nil, servererrs.ErrMeetingAuthCheck.WrapMsg("not authorized to handle this contact request")
	}
	if record.Status != model.ContactRequestPending && !(req.Accept && record.Status == model.ContactRequestAccepting) {
		return nil, servererrs.ErrContactRequestAlreadyHandled.WrapMsg("contact request already handled")
	}

	now := time.Now().UnixMilli()
	newStatus := model.ContactRequestRejected
	if req.Accept {
		newStatus = model.ContactRequestAccepted
		if record.Status == model.ContactRequestPending {
			claimed, err := s.contactDB.UpdateRequestStatus(ctx, reqID, model.ContactRequestPending, model.ContactRequestAccepting, 0)
			if err != nil {
				return nil, err
			}
			if !claimed {
				return nil, servererrs.ErrContactRequestAlreadyHandled.WrapMsg("contact request is being handled")
			}
			record.Status = model.ContactRequestAccepting
		}
	}
	users, err := s.userStorageHandler.FindByUserIDs(ctx, []string{record.FromUserID, record.ToUserID})
	if err != nil {
		return nil, err
	}
	userMap := make(map[string]*model.User, len(users))
	for _, u := range users {
		userMap[u.UserID] = u
	}
	recipient, err := s.profileView(ctx, opID)
	if err != nil {
		return nil, err
	}
	fromView, err := s.profileView(ctx, record.FromUserID)
	if err != nil {
		return nil, err
	}
	forRecipient, err := s.contactProfiles(ctx, recipient, userMap, req.Accept)
	if err != nil {
		return nil, err
	}
	forSender, err := s.contactProfiles(ctx, fromView, userMap, req.Accept)
	if err != nil {
		return nil, err
	}
	var relTo, relFrom *model.ContactRelation
	if req.Accept {
		relTo, err = s.contactDB.EnsurePersonalContact(ctx, record.ToUserID, record.FromUserID)
		if err != nil {
			return nil, err
		}
		relFrom, err = s.contactDB.EnsurePersonalContact(ctx, record.FromUserID, record.ToUserID)
		if err != nil {
			return nil, err
		}
	}
	updated, err := s.contactDB.UpdateRequestStatus(ctx, reqID, record.Status, newStatus, now)
	if err != nil {
		return nil, err
	}
	if !updated {
		return nil, servererrs.ErrContactRequestAlreadyHandled.WrapMsg("contact request already handled")
	}
	record.Status = newStatus
	record.HandledAt = now
	reqDTO := s.buildRequestDTO(record, forRecipient)

	var relDTO *contactrpc.ContactRelationDTO
	if req.Accept {
		d := toRelationDTO(relTo, forRecipient[record.FromUserID])
		relDTO = &d

		if s.eventHub != nil {
			_, _ = s.eventHub.PublishDurableEvent(ctx, record.FromUserID, events.TypeContactRelationUpdated, toRelationDTO(relFrom, forSender[record.ToUserID]))
			_, _ = s.eventHub.PublishDurableEvent(ctx, record.ToUserID, events.TypeContactRelationUpdated, d)
		}
	}
	if s.eventHub != nil {
		_, _ = s.eventHub.PublishDurableEvent(ctx, record.FromUserID, events.TypeContactRequestHandled, s.buildRequestDTO(record, forSender))
		_, _ = s.eventHub.PublishDurableEvent(ctx, record.ToUserID, events.TypeContactRequestHandled, reqDTO)
	}
	return &contactrpc.HandleContactRequestResp{
		Request:  reqDTO,
		Relation: relDTO,
	}, nil
}

func (s *userServer) ListContactRequests(ctx context.Context, req *contactrpc.ListContactRequestsReq) (*contactrpc.ListContactRequestsResp, error) {
	userID := strings.TrimSpace(req.UserID)
	if userID == "" {
		return nil, errs.ErrArgs.WrapMsg("userID is required")
	}
	records, err := s.contactDB.ListRequests(ctx, userID, req.Limit)
	if err != nil {
		return nil, err
	}
	idSet := make(map[string]struct{}, len(records)*2)
	var ids []string
	for _, r := range records {
		for _, id := range []string{r.FromUserID, r.ToUserID} {
			if _, ok := idSet[id]; !ok {
				idSet[id] = struct{}{}
				ids = append(ids, id)
			}
		}
	}
	users, err := s.userStorageHandler.FindByUserIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	userMap := make(map[string]*model.User, len(users))
	for _, u := range users {
		userMap[u.UserID] = u
	}
	view, err := s.profileView(ctx, userID)
	if err != nil {
		return nil, err
	}
	rels, err := s.contactDB.ListRelations(ctx, userID, 0)
	if err != nil {
		return nil, err
	}
	acceptedPeers := make(map[string]bool, len(rels))
	for _, r := range rels {
		if acceptedRelation(r) {
			acceptedPeers[r.TargetUserID] = true
		}
	}
	needDeptIDs := make([]string, 0, len(userMap))
	for id := range userMap {
		if view.needsSharedCheck(acceptedPeers[id]) {
			needDeptIDs = append(needDeptIDs, id)
		}
	}
	deptMap, err := s.preloadUserDepts(ctx, view, needDeptIDs)
	if err != nil {
		return nil, err
	}
	profiles := make(map[string]*contactrpc.UserProfileDTO, len(userMap))
	for id, u := range userMap {
		p := view.projectWithDepts(u, deptMap[id], acceptedPeers[id], false)
		profiles[id] = &p
	}
	out := make([]contactrpc.ContactRequestDTO, 0, len(records))
	var pendingCount int64
	for _, r := range records {
		if r.ToUserID == userID && (r.Status == model.ContactRequestPending || r.Status == model.ContactRequestAccepting) {
			pendingCount++
		}
		out = append(out, s.buildRequestDTO(r, profiles))
	}
	return &contactrpc.ListContactRequestsResp{
		Requests:     out,
		PendingCount: pendingCount,
	}, nil
}

func (s *userServer) CheckBlocked(ctx context.Context, req *contactrpc.CheckBlockedReq) (*contactrpc.CheckBlockedResp, error) {
	blocked, err := s.contactDB.IsBlocked(ctx, req.OwnerUserID, req.TargetUserID)
	if err != nil {
		return nil, err
	}
	return &contactrpc.CheckBlockedResp{Blocked: blocked}, nil
}

func (s *userServer) contactProfiles(ctx context.Context, view profileView, users map[string]*model.User, accepted bool) (map[string]*contactrpc.UserProfileDTO, error) {
	needDeptIDs := make([]string, 0, len(users))
	if view.needsSharedCheck(accepted) {
		for id := range users {
			needDeptIDs = append(needDeptIDs, id)
		}
	}
	deptMap, err := s.preloadUserDepts(ctx, view, needDeptIDs)
	if err != nil {
		return nil, err
	}
	profiles := make(map[string]*contactrpc.UserProfileDTO, len(users))
	for id, u := range users {
		p := view.projectWithDepts(u, deptMap[id], accepted, false)
		profiles[id] = &p
	}
	return profiles, nil
}

func (s *userServer) buildRequestDTO(r *model.ContactRequest, profiles map[string]*contactrpc.UserProfileDTO) contactrpc.ContactRequestDTO {
	status := r.Status
	if status == model.ContactRequestAccepting {
		status = model.ContactRequestPending
	}
	dto := contactrpc.ContactRequestDTO{
		RequestID:   r.RequestID,
		FromUserID:  r.FromUserID,
		ToUserID:    r.ToUserID,
		Greeting:    r.Greeting,
		Status:      status,
		CreatedAtMs: r.CreatedAt,
		HandledAtMs: r.HandledAt,
	}
	dto.FromProfile = profiles[r.FromUserID]
	dto.ToProfile = profiles[r.ToUserID]
	return dto
}
