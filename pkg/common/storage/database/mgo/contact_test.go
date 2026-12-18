package mgo

import (
	"context"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

func TestContactMgoEnsureDepartmentPathEnsuresOrgCode(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))

	mt.Run("empty_slash_path_noop", func(mt *mtest.T) {
		c := &ContactMgo{
			deptColl: mt.DB.Collection("org_department"),
			metaColl: mt.DB.Collection("org_meta"),
		}
		depts, err := c.EnsureDepartmentPath(context.Background(), " / ")
		if err != nil || len(depts) != 0 {
			t.Fatalf("expected nil, nil for blank slash path, got depts=%+v err=%v", depts, err)
		}
	})

	mt.Run("first_department_allocates_org_code_and_dept_code", func(mt *mtest.T) {
		c := &ContactMgo{
			deptColl: mt.DB.Collection("org_department"),
			metaColl: mt.DB.Collection("org_meta"),
		}
		nsMeta := mt.DB.Name() + ".org_meta"
		nsDept := mt.DB.Name() + ".org_department"

		mt.AddMockResponses(
			// 1. EnsureOrgCode -> FindOne(org_code_meta) miss
			mtest.CreateCursorResponse(0, nsMeta, mtest.FirstBatch),
			// 2. EnsureOrgCode -> nextSequence(org_code_seq)
			mtest.CreateSuccessResponse(bson.E{Key: "value", Value: bson.D{
				{Key: "_id", Value: orgCodeSeqDocID},
				{Key: "seq", Value: int64(1)},
			}}),
			// 3. EnsureOrgCode -> UpdateOne(org_code_meta)
			mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int64(1)}, bson.E{Key: "nModified", Value: int64(0)}),
			// 4. EnsureOrgCode -> FindOne(org_code_meta) confirms O00001
			mtest.CreateCursorResponse(0, nsMeta, mtest.FirstBatch, bson.D{
				{Key: "_id", Value: orgCodeMetaDocID},
				{Key: "code", Value: "O00001"},
			}),
			// 5. GetDepartment -> FindOne miss
			mtest.CreateCursorResponse(0, nsDept, mtest.FirstBatch),
			// 6. AllocateDeptCode -> nextSequence(dept_code_seq)
			mtest.CreateSuccessResponse(bson.E{Key: "value", Value: bson.D{
				{Key: "_id", Value: deptCodeSeqDocID},
				{Key: "seq", Value: int64(1)},
			}}),
			// 7. AllocateDeptCode -> CountDocuments(dept_code=D00001) == 0
			mtest.CreateCursorResponse(0, nsDept, mtest.FirstBatch, bson.D{{Key: "n", Value: int64(0)}}),
			// 8. UpsertDepartment -> UpdateOne(org_department)
			mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int64(1)}, bson.E{Key: "nModified", Value: int64(0)}),
		)

		depts, err := c.EnsureDepartmentPath(context.Background(), "研发中心")
		if err != nil {
			t.Fatalf("EnsureDepartmentPath failed: %v", err)
		}
		if len(depts) != 1 || depts[0].Name != "研发中心" || depts[0].DeptCode != "D00001" {
			t.Fatalf("unexpected departments returned: %+v", depts)
		}
	})
}
