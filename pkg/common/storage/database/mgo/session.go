package mgo

import (
	"context"
	"errors"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common/storage/database"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/tools/db/mongoutil"
	"github.com/openimsdk/tools/errs"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type SessionMgo struct {
	coll *mongo.Collection
}

func NewSessionMongo(db *mongo.Database) (database.Session, error) {
	coll := db.Collection("user_sessions")
	_, err := coll.Indexes().CreateMany(context.Background(), []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "session_id", Value: 1}},
			Options: options.Index().SetUnique(true),
		},
		{
			Keys: bson.D{{Key: "refresh_token_hash", Value: 1}},
			Options: options.Index().SetUnique(true).SetPartialFilterExpression(bson.M{
				"refresh_token_hash": bson.M{"$type": "string", "$gt": ""},
			}),
		},
		{
			Keys: bson.D{{Key: "prev_refresh_token_hash", Value: 1}},
			Options: options.Index().SetPartialFilterExpression(bson.M{
				"prev_refresh_token_hash": bson.M{"$type": "string", "$gt": ""},
			}),
		},
		{
			Keys: bson.D{
				{Key: "user_id", Value: 1},
				{Key: "status", Value: 1},
				{Key: "platform_group", Value: 1},
				{Key: "last_active_at_ms", Value: 1},
			},
		},
		{
			Keys: bson.D{
				{Key: "user_id", Value: 1},
				{Key: "device_id", Value: 1},
				{Key: "status", Value: 1},
			},
		},
		{
			Keys:    bson.D{{Key: "expire_at", Value: 1}},
			Options: options.Index().SetExpireAfterSeconds(7 * 24 * 3600),
		},
	})
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return &SessionMgo{coll: coll}, nil
}

func (s *SessionMgo) Create(ctx context.Context, session *model.UserSession) error {
	if session == nil || session.SessionID == "" || session.UserID == "" {
		return errs.ErrArgs.WrapMsg("invalid user session")
	}
	return mongoutil.InsertMany(ctx, s.coll, []*model.UserSession{session})
}

func (s *SessionMgo) TakeBySessionID(ctx context.Context, sessionID string) (*model.UserSession, error) {
	res, err := mongoutil.FindOne[*model.UserSession](ctx, s.coll, bson.M{"session_id": sessionID})
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, errs.ErrRecordNotFound.WrapMsg("session not found")
		}
		return nil, err
	}
	return res, nil
}

func (s *SessionMgo) TakeByRefreshHash(ctx context.Context, rtHash string) (*model.UserSession, error) {
	if rtHash == "" {
		return nil, errs.ErrRecordNotFound.WrapMsg("empty refresh hash")
	}
	res, err := mongoutil.FindOne[*model.UserSession](ctx, s.coll, bson.M{"refresh_token_hash": rtHash})
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, errs.ErrRecordNotFound.WrapMsg("session not found")
		}
		return nil, err
	}
	return res, nil
}

func (s *SessionMgo) TakeByPrevRefreshHash(ctx context.Context, prevRtHash string) (*model.UserSession, error) {
	if prevRtHash == "" {
		return nil, errs.ErrRecordNotFound.WrapMsg("empty prev refresh hash")
	}
	res, err := mongoutil.FindOne[*model.UserSession](ctx, s.coll, bson.M{"prev_refresh_token_hash": prevRtHash})
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, errs.ErrRecordNotFound.WrapMsg("session not found")
		}
		return nil, err
	}
	return res, nil
}

func (s *SessionMgo) ListActiveByUserID(ctx context.Context, userID string) ([]*model.UserSession, error) {
	if userID == "" {
		return []*model.UserSession{}, nil
	}
	nowMs := time.Now().UnixMilli()
	filter := bson.M{
		"user_id":       userID,
		"status":        model.SessionStatusActive,
		"expires_at_ms": bson.M{"$gt": nowMs},
	}
	opts := options.Find().SetSort(bson.D{{Key: "last_active_at_ms", Value: -1}})
	return mongoutil.Find[*model.UserSession](ctx, s.coll, filter, opts)
}

func (s *SessionMgo) ListActiveByUserAndGroup(ctx context.Context, userID, platformGroup string) ([]*model.UserSession, error) {
	if userID == "" {
		return []*model.UserSession{}, nil
	}
	nowMs := time.Now().UnixMilli()
	filter := bson.M{
		"user_id":        userID,
		"status":         model.SessionStatusActive,
		"platform_group": platformGroup,
		"expires_at_ms":  bson.M{"$gt": nowMs},
	}
	opts := options.Find().SetSort(bson.D{{Key: "last_active_at_ms", Value: 1}})
	return mongoutil.Find[*model.UserSession](ctx, s.coll, filter, opts)
}

func (s *SessionMgo) CASRotateRefresh(
	ctx context.Context,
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
) (*model.UserSession, error) {
	filter := bson.M{
		"session_id":         sessionID,
		"status":             model.SessionStatusActive,
		"token_version":      expectedVersion,
		"refresh_token_hash": expectedCurHash,
	}
	if unackedRotations > 0 {
		filter["current_ver_acked"] = false
		filter["unacked_rotations"] = unackedRotations - 1
	}
	setDoc := bson.M{
		"prev_refresh_token_hash": expectedCurHash,
		"refresh_token_hash":      newHash,
		"prev_rotated_at_ms":      rotatedAtMs,
		"grace_until_ms":          graceUntilMs,
		"token_version":           expectedVersion + 1,
		"current_ver_acked":       false,
		"unacked_rotations":       unackedRotations,
		"user_auth_epoch":         userAuthEpoch,
		"access_jti":              newAccessJTI,
		"last_active_at_ms":       rotatedAtMs,
		"expires_at_ms":           newExpiresAtMs,
		"expire_at":               newExpireAt,
	}
	if clientIP != "" {
		setDoc["last_ip"] = clientIP
	}
	opts := options.FindOneAndUpdate().SetReturnDocument(options.After)
	var updated model.UserSession
	err := s.coll.FindOneAndUpdate(ctx, filter, bson.M{"$set": setDoc}, opts).Decode(&updated)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, errs.ErrRecordNotFound.WrapMsg("session cas conflict or revoked")
		}
		return nil, errs.Wrap(err)
	}
	return &updated, nil
}

func (s *SessionMgo) MarkCurrentVerAcked(ctx context.Context, sessionID string, tokenVersion int64) error {
	filter := bson.M{
		"session_id":        sessionID,
		"token_version":     tokenVersion,
		"current_ver_acked": false,
	}
	update := bson.M{
		"$set": bson.M{
			"current_ver_acked": true,
			"unacked_rotations": 0,
		},
	}
	_, err := s.coll.UpdateOne(ctx, filter, update)
	return errs.Wrap(err)
}

func (s *SessionMgo) RevokeBySessionIDs(ctx context.Context, sessionIDs []string, reason string, revokedAtMs int64, expireAt time.Time) error {
	if len(sessionIDs) == 0 {
		return nil
	}
	filter := bson.M{
		"session_id": bson.M{"$in": sessionIDs},
		"status":     model.SessionStatusActive,
	}
	update := bson.M{
		"$set": bson.M{
			"status":         model.SessionStatusRevoked,
			"revoked_reason": reason,
			"revoked_at_ms":  revokedAtMs,
			"expire_at":      expireAt,
		},
	}
	_, err := s.coll.UpdateMany(ctx, filter, update)
	return errs.Wrap(err)
}

func (s *SessionMgo) RevokeAllByUserID(ctx context.Context, userID string, reason string, revokedAtMs int64, expireAt time.Time) ([]*model.UserSession, error) {
	if userID == "" {
		return nil, nil
	}
	active, err := s.ListActiveByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(active) == 0 {
		return []*model.UserSession{}, nil
	}
	ids := make([]string, 0, len(active))
	for _, sess := range active {
		ids = append(ids, sess.SessionID)
	}
	if err := s.RevokeBySessionIDs(ctx, ids, reason, revokedAtMs, expireAt); err != nil {
		return nil, err
	}
	return active, nil
}
