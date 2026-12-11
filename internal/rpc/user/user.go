// Copyright © 2023 OpenIM. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package user

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common"
	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/openmeeting-server/pkg/common/constant"
	"github.com/openimsdk/openmeeting-server/pkg/common/convert"
	"github.com/openimsdk/openmeeting-server/pkg/common/prommetrics"
	"github.com/openimsdk/openmeeting-server/pkg/common/securetools"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/cache/redis"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/controller"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/database"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/database/mgo"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/openmeeting-server/pkg/common/token"
	"github.com/openimsdk/openmeeting-server/pkg/contactrpc"
	"github.com/openimsdk/openmeeting-server/pkg/events"
	"github.com/openimsdk/openmeeting-server/pkg/rpcclient"
	"github.com/openimsdk/openmeeting-server/pkg/sessionrpc"
	sysConstant "github.com/openimsdk/protocol/constant"
	pbuser "github.com/openimsdk/protocol/openmeeting/user"
	"github.com/openimsdk/tools/db/mongoutil"
	"github.com/openimsdk/tools/db/redisutil"
	registry "github.com/openimsdk/tools/discovery"
	"github.com/openimsdk/tools/errs"
	"github.com/openimsdk/tools/utils/datautil"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type userServer struct {
	userStorageHandler controller.User
	sessionStore       controller.Session
	contactDB          database.Contact
	eventHub           *events.Hub
	RegisterCenter     registry.SvcDiscoveryRegistry
	config             *Config
	tokenVerify        *token.Token
	meetingRpc         *rpcclient.Meeting
}

type Config struct {
	Rpc       config.User
	Redis     config.Redis
	Mongo     config.Mongo
	Discovery config.Discovery
	Share     config.Share
}

func Start(ctx context.Context, config *Config, client registry.SvcDiscoveryRegistry, server *grpc.Server) error {
	if err := config.Rpc.EffectiveToken().ValidateSigningSecrets(); err != nil {
		return err
	}
	mgoCli, err := mongoutil.NewMongoDB(ctx, config.Mongo.Build())
	if err != nil {
		return err
	}
	rdb, err := redisutil.NewRedisClient(ctx, config.Redis.Build())
	if err != nil {
		return err
	}

	userDB, err := mgo.NewUserMongo(mgoCli.GetDB())
	if err != nil {
		return err
	}
	sessionDB, err := mgo.NewSessionMongo(mgoCli.GetDB())
	if err != nil {
		return err
	}
	contactDB, err := mgo.NewContactMongo(mgoCli.GetDB())
	if err != nil {
		return err
	}
	effTok := config.Rpc.EffectiveToken()
	userCache := redis.NewUser(rdb, userDB, redis.GetDefaultOpt())
	database := controller.NewUser(userDB, userCache, mgoCli.GetTx())
	sessionCache := redis.NewSession(rdb, effTok.Secret, effTok.PreviousSecrets...)
	sessionStore := controller.NewSession(sessionDB, sessionCache)
	tokenVerify := token.NewWithOptions(token.TokenOptions{
		Secret:          effTok.Secret,
		PreviousSecrets: effTok.PreviousSecrets,
		Expires:         time.Duration(effTok.AccessExpireSeconds) * time.Second,
	})
	// init rpc client here
	meetingRpc := rpcclient.NewMeeting(client, config.Share.RpcRegisterName.Meeting)

	u := &userServer{
		userStorageHandler: database,
		sessionStore:       sessionStore,
		contactDB:          contactDB,
		eventHub:           events.NewHub(rdb),
		RegisterCenter:     client,
		config:             config,
		tokenVerify:        tokenVerify,
		meetingRpc:         meetingRpc,
	}
	pbuser.RegisterUserServer(server, u)
	contactrpc.RegisterContactDirectoryServiceServer(server, u)
	sessionrpc.RegisterSessionAuthServiceServer(server, u)
	return nil
}

func (s *userServer) GetDesignateUsers(ctx context.Context, req *pbuser.GetDesignateUsersReq) (resp *pbuser.GetDesignateUsersResp, err error) {
	resp = &pbuser.GetDesignateUsersResp{}
	users, err := s.userStorageHandler.FindWithError(ctx, req.UserIDs)
	if err != nil {
		return nil, err
	}

	resp.UsersInfo = convert.UsersDB2Pb(users)
	return resp, nil
}

func (s *userServer) UserRegister(ctx context.Context, req *pbuser.UserRegisterReq) (resp *pbuser.UserRegisterResp, err error) {
	resp = &pbuser.UserRegisterResp{}
	if len(req.Users) == 0 {
		return nil, errs.ErrArgs.WrapMsg("users is empty")
	}

	if datautil.DuplicateAny(req.Users, func(e *pbuser.UserInfo) string { return e.UserID }) {
		return nil, servererrs.ErrRegisteredAlready.WrapMsg("userID repeated")
	}
	userIDs := make([]string, 0)
	for _, user := range req.Users {
		if user.UserID == "" {
			return nil, errs.ErrArgs.WrapMsg("userID is empty")
		}
		if strings.Contains(user.UserID, ":") {
			return nil, errs.ErrArgs.WrapMsg("userID contains ':' is invalid userID")
		}
		userIDs = append(userIDs, user.UserID)
	}
	users := make([]*model.User, 0, len(req.Users))
	for _, user := range req.Users {
		users = append(users, &model.User{
			UserID:   user.UserID,
			Nickname: user.Nickname,
		})
	}
	if err := s.userStorageHandler.Create(ctx, users); err != nil {
		return nil, err
	}

	prommetrics.UserRegisterCounter.Inc()

	return resp, nil
}

func (s *userServer) UserLogin(ctx context.Context, req *pbuser.UserLoginReq) (*pbuser.UserLoginResp, error) {
	loginResp, err := s.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{
		Account:  req.Account,
		Password: req.Password,
	})
	if err != nil {
		return &pbuser.UserLoginResp{}, err
	}
	return &pbuser.UserLoginResp{
		UserID:   loginResp.UserID,
		Token:    loginResp.Token,
		Nickname: loginResp.Nickname,
	}, nil
}

func (s *userServer) GetUserToken(ctx context.Context, req *pbuser.GetUserTokenReq) (*pbuser.GetUserTokenResp, error) {
	resp := &pbuser.GetUserTokenResp{}
	userToken, err := s.userStorageHandler.GetToken(ctx, req.UserID)
	if err != nil {
		return resp, servererrs.ErrUserTokenNotFoundErr.WrapMsg("get user token failed")
	}
	resp.Token = userToken
	return resp, nil
}

func (s *userServer) GetUserInfo(ctx context.Context, req *pbuser.GetUserInfoReq) (*pbuser.GetUserInfoResp, error) {
	resp := &pbuser.GetUserInfoResp{}
	userInfo, err := s.userStorageHandler.FindWithError(ctx, []string{req.UserID})
	if err != nil {
		if errors.Is(err, errs.ErrRecordNotFound) {
			return resp, servererrs.ErrUserAccountNotFoundErr.WrapMsg("not found user")
		}
		return resp, servererrs.ErrDatabase.WrapMsg("get user failed")
	}
	resp.Account = userInfo[0].Account
	resp.Nickname = userInfo[0].Nickname
	resp.UserID = userInfo[0].UserID
	return resp, nil
}

func resolveAuthenticatedUser(ctx context.Context, requested string) (string, error) {
	targetUserID := strings.TrimSpace(requested)
	if opVal, err := common.GetKeyFromContext(ctx, sysConstant.OpUserID); err == nil {
		if opUserID, ok := opVal.(string); ok {
			opUserID = strings.TrimSpace(opUserID)
			if opUserID != "" {
				if targetUserID != "" && targetUserID != opUserID {
					return "", errs.ErrNoPermission.WrapMsg("userID does not match authenticated token user")
				}
				return opUserID, nil
			}
		}
	}
	return targetUserID, nil
}

func (s *userServer) UpdateUserPassword(ctx context.Context, req *pbuser.UpdateUserPasswordReq) (*pbuser.UpdateUserPasswordResp, error) {
	resp := &pbuser.UpdateUserPasswordResp{}
	if req == nil {
		return resp, errs.ErrArgs.WrapMsg("request is nil")
	}
	md, _ := metadata.FromIncomingContext(ctx)
	verifyValues := md.Get("cohavora-verify-current-password")
	currValues := md.Get("cohavora-current-password-bin")
	if len(currValues) == 0 {
		currValues = md.Get("cohavora-current-password")
	}
	mustVerifyCurrent := len(verifyValues) > 0 && verifyValues[0] == "true"
	hasCurrent := len(currValues) > 0
	var currentPassword string
	if hasCurrent {
		currentPassword = currValues[0]
	}
	return resp, s.changePassword(ctx, req.UserID, req.Password, currentPassword, mustVerifyCurrent || hasCurrent)
}

func (s *userServer) ChangePassword(ctx context.Context, req *sessionrpc.ChangePasswordReq) (*sessionrpc.ChangePasswordResp, error) {
	if req == nil {
		return nil, errs.ErrArgs.WrapMsg("request is nil")
	}
	return &sessionrpc.ChangePasswordResp{}, s.changePassword(ctx, req.UserID, req.Password, req.CurrentPassword, true)
}

func (s *userServer) changePassword(ctx context.Context, userID, password, currentPassword string, verifyCurrent bool) error {
	targetUserID, err := resolveAuthenticatedUser(ctx, userID)
	if err != nil {
		return err
	}
	if targetUserID == "" {
		return errs.ErrArgs.WrapMsg("userID is required")
	}
	trimmedNew := strings.TrimSpace(password)
	if len(trimmedNew) < 6 || len(password) > 72 {
		return errs.ErrArgs.WrapMsg("password must contain 6-72 bytes")
	}
	if verifyCurrent && currentPassword == "" {
		return errs.ErrArgs.WrapMsg("currentPassword is required")
	}
	users, err := s.userStorageHandler.FindWithError(ctx, []string{targetUserID})
	if err != nil || len(users) == 0 || users[0] == nil {
		return servererrs.ErrUserAccountNotFoundErr.WrapMsg("not found user")
	}
	if verifyCurrent {
		if !securetools.CheckPassword(currentPassword, users[0].Password, users[0].SaltValue) {
			return servererrs.ErrUserPasswordError.WrapMsg("wrong password")
		}
		if password == currentPassword {
			return errs.ErrArgs.WrapMsg("new password must differ from current password")
		}
	}
	newHash, err := securetools.HashPassword(password)
	if err != nil {
		return err
	}
	if err := s.userStorageHandler.UpdateProfile(ctx, targetUserID, users[0].Account, map[string]any{
		"password":   newHash,
		"salt_value": "",
	}); err != nil {
		return err
	}
	// Policy 3A: revoke all sessions across every device (including the caller) on password change.
	s.revokeAllUserSessionsAndNotify(ctx, targetUserID, users[0].Account, model.RevokeReasonPasswordChanged, true)
	return nil
}

func (s *userServer) ClearUserToken(ctx context.Context, req *pbuser.ClearUserTokenReq) (*pbuser.ClearUserTokenResp, error) {
	resp := &pbuser.ClearUserTokenResp{}

	if err := s.userStorageHandler.StoreToken(ctx, req.UserID, constant.KickOffMeetingMsg); err != nil {
		return resp, errs.WrapMsg(err, "clear user token failed", "user", req.UserID)
	}

	return resp, nil
}

func (s *userServer) UserLogout(ctx context.Context, req *pbuser.LogoutReq) (*pbuser.LogoutResp, error) {
	if _, err := s.LogoutSession(ctx, &sessionrpc.LogoutSessionReq{
		UserID:    req.UserID,
		SessionID: extractMetadataValue(ctx, MetaSessionID),
	}); err != nil {
		return &pbuser.LogoutResp{}, err
	}
	return &pbuser.LogoutResp{}, nil
}

func (s *userServer) ParseToken(ctx context.Context, req *pbuser.ParseTokenReq) (*pbuser.ParseTokenResp, error) {
	validated, err := s.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: req.Token})
	if err != nil {
		return nil, err
	}
	return &pbuser.ParseTokenResp{
		UserID: validated.UserID,
	}, nil
}
