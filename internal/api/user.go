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

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	apiMw "github.com/openimsdk/openmeeting-server/internal/api/mw"
	"github.com/openimsdk/openmeeting-server/pkg/common/token"
	"github.com/openimsdk/openmeeting-server/pkg/sessionrpc"
	"github.com/openimsdk/protocol/constant"
	"github.com/openimsdk/protocol/openmeeting/user"
	"github.com/openimsdk/tools/a2r"
	"github.com/openimsdk/tools/apiresp"
	"github.com/openimsdk/tools/errs"
)

type UserApi struct {
	Client        user.UserClient
	SessionClient sessionrpc.SessionAuthServiceClient
	RefreshLimit  *apiMw.DualBucketLimiter
}

func NewUserApi(client user.UserClient) *UserApi {
	return &UserApi{Client: client}
}

func NewUserApiWithSession(client user.UserClient, sessionClient sessionrpc.SessionAuthServiceClient, refreshLimit *apiMw.DualBucketLimiter) *UserApi {
	return &UserApi{
		Client:        client,
		SessionClient: sessionClient,
		RefreshLimit:  refreshLimit,
	}
}

const maxAuthRequestBodyBytes int64 = 64 << 10

func (u *UserApi) UserLogin(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAuthRequestBodyBytes)
	if u.SessionClient == nil {
		a2r.Call(user.UserClient.UserLogin, u.Client, c)
		return
	}
	rawBody, err := io.ReadAll(c.Request.Body)
	if err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("read body failed"))
		return
	}
	var req sessionrpc.LoginWithSessionReq
	if err := json.Unmarshal(rawBody, &req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	req.ClientIP = c.ClientIP()
	resp, err := u.SessionClient.LoginWithSession(c, &req)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}

func (u *UserApi) RefreshToken(c *gin.Context) {
	if u.SessionClient == nil {
		apiresp.GinError(c, errs.ErrInternalServer.WrapMsg("session service unavailable"))
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAuthRequestBodyBytes)
	rawBody, err := io.ReadAll(c.Request.Body)
	if err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("read body failed"))
		return
	}
	var req sessionrpc.RefreshTokenReq
	if err := json.Unmarshal(rawBody, &req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	if u.RefreshLimit != nil {
		fineKey := strings.TrimSpace(req.DeviceID)
		if fineKey == "" && req.RefreshToken != "" {
			h := token.HashRefreshToken(req.RefreshToken)
			if len(h) >= 16 {
				fineKey = h[:16]
			}
		}
		if !u.RefreshLimit.Allow(c, fineKey, c.ClientIP()) {
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"errCode": http.StatusTooManyRequests,
				"errMsg":  "too many refresh requests, please try again later",
			})
			return
		}
	}
	req.ClientIP = c.ClientIP()
	resp, err := u.SessionClient.RefreshToken(c, &req)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}

func (u *UserApi) ListUserSessions(c *gin.Context) {
	if u.SessionClient == nil {
		apiresp.GinSuccess(c, &sessionrpc.ListUserSessionsResp{Sessions: []sessionrpc.SessionDTO{}})
		return
	}
	resp, err := u.SessionClient.ListUserSessions(c, &sessionrpc.ListUserSessionsReq{
		UserID:           opUserID(c),
		CurrentSessionID: c.GetString(apiMw.CtxSessionID),
	})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}

func (u *UserApi) RevokeSession(c *gin.Context) {
	if u.SessionClient == nil {
		apiresp.GinError(c, errs.ErrInternalServer.WrapMsg("session service unavailable"))
		return
	}
	var req struct {
		SessionID string `json:"sessionID"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	resp, err := u.SessionClient.RevokeSession(c, &sessionrpc.RevokeSessionReq{
		UserID:           opUserID(c),
		TargetSessionID:  req.SessionID,
		CurrentSessionID: c.GetString(apiMw.CtxSessionID),
	})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}

func (u *UserApi) GetUsersPublicInfo(c *gin.Context) {
	a2r.Call(user.UserClient.GetDesignateUsers, u.Client, c)
}

func (u *UserApi) UpdateUserPassword(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAuthRequestBodyBytes)
	rawBody, err := io.ReadAll(c.Request.Body)
	if err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("read body failed"))
		return
	}
	var body sessionrpc.ChangePasswordReq
	if err := json.Unmarshal(rawBody, &body); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	if body.UserID == "" {
		body.UserID = opUserID(c)
	}
	if u.SessionClient != nil {
		resp, err := u.SessionClient.ChangePassword(c, &body)
		if err != nil {
			apiresp.GinError(c, err)
			return
		}
		apiresp.GinSuccess(c, resp)
		return
	}
	req := user.UpdateUserPasswordReq{
		UserID:   body.UserID,
		Password: body.Password,
	}
	const verifyKey = "cohavora-verify-current-password"
	const currentKey = "cohavora-current-password-bin"
	inherited, _ := c.Value(constant.RpcCustomHeader).([]string)
	keys := append(append([]string(nil), inherited...), verifyKey, currentKey)
	ctx := context.WithValue(c, constant.RpcCustomHeader, keys)
	ctx = context.WithValue(ctx, verifyKey, []string{"true"})
	ctx = context.WithValue(ctx, currentKey, []string{body.CurrentPassword})
	resp, err := u.Client.UpdateUserPassword(ctx, &req)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}

func (u *UserApi) UserLogout(c *gin.Context) {
	if u.SessionClient == nil {
		a2r.Call(user.UserClient.UserLogout, u.Client, c)
		return
	}
	var body struct {
		UserID string `json:"userID"`
	}
	_ = c.ShouldBindJSON(&body)
	req := &sessionrpc.LogoutSessionReq{
		UserID:    body.UserID,
		SessionID: c.GetString(apiMw.CtxSessionID),
	}
	if op := opUserID(c); op != "" && req.UserID == "" {
		req.UserID = op
	}
	resp, err := u.SessionClient.LogoutSession(c, req)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}
