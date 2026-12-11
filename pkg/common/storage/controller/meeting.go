package controller

import (
	"context"
	"errors"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/cache"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/database"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/tools/db/tx"
	"github.com/openimsdk/tools/errs"
	"github.com/openimsdk/tools/utils/datautil"
	"go.mongodb.org/mongo-driver/mongo"
)

type Meeting interface {
	// TakeWithError Get the information of the specified meeting. If the meetingID is not found, it will also return an error
	TakeWithError(ctx context.Context, meetingID string) (meeting *model.MeetingInfo, err error) //1
	// Create Insert multiple external guarantees that the meetingID is not repeated and does not exist in the storage
	Create(ctx context.Context, meetings []*model.MeetingInfo) (err error) //1
	Update(ctx context.Context, meetingID string, updateData map[string]any) (err error)
	Delete(ctx context.Context, meetingID string) (err error)
	FindByStatus(ctx context.Context, status []string, userID string) ([]*model.MeetingInfo, error)
	FindByMeetingIDs(ctx context.Context, meetingIDs []string) ([]*model.MeetingInfo, error)
	TakeCatalog(ctx context.Context, meetingID string) (*model.MeetingInfo, error)
	GenerateMeetingID(ctx context.Context) (string, error)
}

type MeetingStorageManager struct {
	tx    tx.Tx
	db    database.Meeting
	cache cache.Meeting
}

func NewMeeting(meetingDB database.Meeting, cache cache.Meeting, tx tx.Tx) Meeting {
	return &MeetingStorageManager{db: meetingDB, cache: cache, tx: tx}
}

// TakeWithError Get the information of the specified user and return an error if the userID is not found.
func (u *MeetingStorageManager) TakeWithError(ctx context.Context, meetingID string) (*model.MeetingInfo, error) {
	meeting, err := u.cache.GetMeetingByID(ctx, meetingID)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, errs.ErrRecordNotFound.WrapMsg("meeting record not found")
	}
	return meeting, err
}

// Create Insert multiple external guarantees that the userID is not repeated and does not exist in the storage.
func (u *MeetingStorageManager) Create(ctx context.Context, meetings []*model.MeetingInfo) (err error) {
	return u.tx.Transaction(ctx, func(ctx context.Context) error {
		if err = u.db.Create(ctx, meetings); err != nil {
			return errs.WrapMsg(err, "create meeting data failed")
		}
		return u.cache.DelMeeting(datautil.Slice(meetings, func(e *model.MeetingInfo) string {
			return e.MeetingID
		})...).ExecDel(ctx)
	})
}

func (u *MeetingStorageManager) Update(ctx context.Context, meetingID string, updateData map[string]any) (err error) {
	return u.tx.Transaction(ctx, func(ctx context.Context) error {
		if err = u.db.Update(ctx, meetingID, updateData); err != nil {
			return errs.WrapMsg(err, "update meeting info failed, meetingID:", meetingID)
		}
		return u.cache.DelMeeting(meetingID).ExecDel(ctx)
	})
}

func (u *MeetingStorageManager) Delete(ctx context.Context, meetingID string) (err error) {
	return u.tx.Transaction(ctx, func(ctx context.Context) error {
		if err = u.db.Delete(ctx, meetingID); err != nil {
			return errs.WrapMsg(err, "delete meeting info failed, meetingID:", meetingID)
		}
		return u.cache.DelMeeting(meetingID).ExecDel(ctx)
	})
}

func (u *MeetingStorageManager) FindByStatus(ctx context.Context, status []string, userID string) ([]*model.MeetingInfo, error) {
	return u.db.FindByStatus(ctx, status, userID)
}

func (u *MeetingStorageManager) FindByMeetingIDs(ctx context.Context, meetingIDs []string) ([]*model.MeetingInfo, error) {
	return u.db.FindByMeetingIDs(ctx, meetingIDs)
}

func (u *MeetingStorageManager) GenerateMeetingID(ctx context.Context) (string, error) {
	return u.cache.GenerateMeetingID(ctx)
}

// TakeCatalog preserves the catalog's direct database reads. Session caches may
// contain a previous status and must not decide whether a hosted room is listed.
func (u *MeetingStorageManager) TakeCatalog(ctx context.Context, meetingID string) (*model.MeetingInfo, error) {
	meeting, err := u.db.Take(ctx, meetingID)
	// Direct Mongo reads retain ErrNoDocuments below the RPC middleware. Match
	// the cache's not-found contract so foreign or concurrently deleted rooms
	// do not turn a shared LiveKit snapshot into a failed business catalog.
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, errs.ErrRecordNotFound.WrapMsg("meeting catalog record not found")
	}
	return meeting, err
}
