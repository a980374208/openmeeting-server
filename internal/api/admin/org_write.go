package admin

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/database"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/tools/apiresp"
	"github.com/openimsdk/tools/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// Freeze allocated IDs and user-specific writes before mutating the directory.
// Mongo standalone installations cannot use multi-document transactions.
type orgWritePlan struct {
	RequestKey              string
	Version                 int64
	Visibility              *string
	WorkDetails, TreeCounts *bool
	Replace                 bool
	Departments             []*model.OrgDepartment
	Members                 []*model.UserDepartmentMember
	Remap                   map[string]string
	Users                   []orgUserWrite
}
type orgEmployeeUpdate struct {
	Title       string
	Departments []string
}
type orgUserWrite struct {
	UserID, Account, Nickname, EmployeeNo string
	Title                                 *string
	Departments, Tokens                   *[]string
	Create, Remove                        *model.OrgEmployeeRecord
	Refresh                               *orgEmployeeUpdate
}
type orgWriteJournal interface {
	Pending(context.Context) (*orgWritePlan, error)
	Save(context.Context, *orgWritePlan) error
	Finish(context.Context, string) error
}
type mongoOrgJournal struct{ collection *mongo.Collection }

const orgWriteDocument = "pending_org_write"

func orgRequestKey(req applyOrgSnapshotReq, compact bool) (string, error) {
	raw, err := json.Marshal(struct {
		Request applyOrgSnapshotReq
		Compact bool
	}{req, compact})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
func encodeOrgWritePlan(p *orgWritePlan) ([]byte, error) {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if err := json.NewEncoder(w).Encode(p); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
func decodeOrgWritePlan(raw []byte) (*orgWritePlan, error) {
	r, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var p orgWritePlan
	if err := json.NewDecoder(r).Decode(&p); err != nil {
		return nil, err
	}
	return &p, nil
}
func (j mongoOrgJournal) Save(ctx context.Context, p *orgWritePlan) error {
	encoded, err := encodeOrgWritePlan(p)
	if err != nil {
		return err
	}
	_, err = j.collection.InsertOne(ctx, bson.M{"_id": orgWriteDocument, "key": p.RequestKey, "plan": encoded})
	return err
}
func (j mongoOrgJournal) Pending(ctx context.Context) (*orgWritePlan, error) {
	var doc struct{ Plan []byte }
	err := j.collection.FindOne(ctx, bson.M{"_id": orgWriteDocument}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeOrgWritePlan(doc.Plan)
}
func (j mongoOrgJournal) Finish(ctx context.Context, key string) error {
	_, err := j.collection.DeleteOne(ctx, bson.M{"_id": orgWriteDocument, "key": key})
	return err
}

func (a *ApiAdmin) commitOrgWrite(c *gin.Context, plan *orgWritePlan, compact bool) {
	if a.orgJournal != nil {
		if err := a.orgJournal.Save(c, plan); err != nil {
			apiresp.GinError(c, err)
			return
		}
	}
	version, err := a.applyOrgWrite(c, plan)
	if err != nil {
		if errors.Is(err, database.ErrOrgWriteSuperseded) {
			c.JSON(http.StatusConflict, gin.H{"errCode": http.StatusConflict, "errMsg": "组织架构已被其他操作更新，请刷新后重试。"})
			return
		}
		apiresp.GinError(c, err)
		return
	}
	a.finishOrgApply(c, version, plan.updatedUsers(), compact, plan.Remap)
}
func (p *orgWritePlan) updatedUsers() int {
	n := 0
	for _, w := range p.Users {
		if w.Tokens != nil {
			n++
		}
	}
	return n
}
func (a *ApiAdmin) resumeOrgWrite(ctx context.Context) (*orgWritePlan, int64, error) {
	if a.orgJournal == nil {
		return nil, 0, nil
	}
	p, err := a.orgJournal.Pending(ctx)
	if err != nil || p == nil {
		return nil, 0, err
	}
	version, err := a.applyOrgWrite(ctx, p)
	if errors.Is(err, database.ErrOrgWriteSuperseded) {
		log.ZWarn(ctx, "discarded superseded pending org write", err, "requestKey", p.RequestKey, "planVersion", p.Version)
		return nil, 0, nil
	}
	return p, version, err
}
func (a *ApiAdmin) finishPendingOrgWrite(ctx context.Context) error {
	p, version, err := a.resumeOrgWrite(ctx)
	if err == nil && p != nil && a.eventHub != nil {
		_ = a.eventHub.PublishOrgTreeUpdated(ctx, version)
	}
	return err
}
func (a *ApiAdmin) withSettledOrgRead(ctx context.Context, fn func() error) error {
	a.orgMu.RLock()
	if a.orgJournal != nil {
		pending, err := a.orgJournal.Pending(ctx)
		if err != nil {
			a.orgMu.RUnlock()
			return err
		}
		if pending != nil {
			a.orgMu.RUnlock()
			a.orgMu.Lock()
			err = a.finishPendingOrgWrite(ctx)
			a.orgMu.Unlock()
			if err != nil {
				return err
			}
			a.orgMu.RLock()
		}
	}
	defer a.orgMu.RUnlock()
	return fn()
}
func (a *ApiAdmin) applyOrgWrite(ctx context.Context, p *orgWritePlan) (int64, error) {
	_, currentVersion, err := a.contactDB.ListDepartments(ctx)
	if err != nil {
		return 0, err
	}
	if currentVersion == p.Version {
		// All preceding writes already committed before journal Finish failed.
		if a.orgJournal != nil {
			if err := a.orgJournal.Finish(ctx, p.RequestKey); err != nil {
				return 0, err
			}
		}
		return currentVersion, nil
	}
	if currentVersion > p.Version {
		if a.orgJournal != nil {
			if finishErr := a.orgJournal.Finish(ctx, p.RequestKey); finishErr != nil {
				return 0, finishErr
			}
		}
		return 0, database.ErrOrgWriteSuperseded
	}
	for _, w := range p.Users {
		if err := a.applyOrgUser(ctx, w); err != nil {
			return 0, fmt.Errorf("apply organization user write: %w", err)
		}
	}
	if err := a.saveOrgSettings(ctx, applyOrgSnapshotReq{MemberVisibility: p.Visibility, CrossDepartmentProfileDetails: p.WorkDetails, OrgTreeMemberCounts: p.TreeCounts}); err != nil {
		return 0, err
	}
	var version int64
	if p.Replace {
		version, err = a.contactDB.ReplaceOrgSnapshot(ctx, p.Departments, p.Members, p.Version)
	} else {
		_, version, err = a.contactDB.ListDepartments(ctx)
		if err == nil && version < p.Version {
			version, err = a.contactDB.BumpOrgTreeVersion(ctx, p.Version)
		}
	}
	if err != nil {
		if errors.Is(err, database.ErrOrgWriteSuperseded) && a.orgJournal != nil {
			_ = a.orgJournal.Finish(ctx, p.RequestKey)
		}
		return 0, err
	}
	if a.orgJournal != nil {
		return version, a.orgJournal.Finish(ctx, p.RequestKey)
	}
	return version, nil
}
func (a *ApiAdmin) applyOrgUser(ctx context.Context, w orgUserWrite) error {
	if w.Create != nil {
		if err := a.contactDB.CreateEmployeeRecord(ctx, w.Create); err != nil {
			return err
		}
	}
	if r := w.Remove; r != nil {
		if _, err := a.contactDB.MarkEmployeeRecordRemoved(ctx, r.UserID, r.RemovedAt, r.RemovedReason, r.RemovedByUserID, r.RemovedByAccount, r.DeptNames); err != nil {
			return err
		}
	}
	if r := w.Refresh; r != nil {
		if err := a.contactDB.UpdateActiveEmployeeRecord(ctx, w.UserID, w.Nickname, r.Title, r.Departments); err != nil {
			return err
		}
	}
	if w.Tokens == nil {
		return nil
	}
	fields := map[string]any{"search_tokens": *w.Tokens}
	if w.EmployeeNo != "" {
		fields["employee_no"] = w.EmployeeNo
	}
	if w.Title != nil {
		fields["job_title"] = *w.Title
	}
	if w.Departments != nil {
		fields["primary_dept_ids"] = *w.Departments
	}
	return a.userStorageHandler.UpdateProfile(ctx, w.UserID, w.Account, fields)
}
