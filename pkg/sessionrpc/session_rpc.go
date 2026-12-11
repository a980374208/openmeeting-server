package sessionrpc

import (
	"context"
	"encoding/json"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const (
	serviceName                 = "openmeeting.user.SessionAuthService"
	methodLoginWithSession      = "/" + serviceName + "/LoginWithSession"
	methodChangePassword        = "/" + serviceName + "/ChangePassword"
	methodRefreshToken          = "/" + serviceName + "/RefreshToken"
	methodValidateAccessToken   = "/" + serviceName + "/ValidateAccessToken"
	methodLogoutSession         = "/" + serviceName + "/LogoutSession"
	methodListUserSessions      = "/" + serviceName + "/ListUserSessions"
	methodRevokeSession         = "/" + serviceName + "/RevokeSession"
	methodRevokeAllUserSessions = "/" + serviceName + "/RevokeAllUserSessions"
	methodSetUserAccountStatus  = "/" + serviceName + "/SetUserAccountStatus"
	methodAckSessionVersion     = "/" + serviceName + "/AckSessionVersion"
)

type ChangePasswordReq struct {
	UserID          string `json:"userID"`
	Password        string `json:"password"`
	CurrentPassword string `json:"currentPassword"`
}
type ChangePasswordResp struct{}

type SessionDTO struct {
	SessionID      string `json:"sessionID"`
	DeviceID       string `json:"deviceID"`
	DeviceName     string `json:"deviceName,omitempty"`
	AppVersion     string `json:"appVersion,omitempty"`
	Platform       string `json:"platform"`
	PlatformGroup  string `json:"platformGroup"`
	CreatedAtMs    int64  `json:"createdAtMs"`
	LastActiveAtMs int64  `json:"lastActiveAtMs"`
	IsCurrent      bool   `json:"isCurrent"`
	Online         bool   `json:"online"`
}

type LoginWithSessionReq struct {
	Account    string `json:"account"`
	Password   string `json:"password"`
	DeviceID   string `json:"deviceID,omitempty"`
	Platform   string `json:"platform,omitempty"`
	DeviceName string `json:"deviceName,omitempty"`
	AppVersion string `json:"appVersion,omitempty"`
	ClientIP   string `json:"clientIP,omitempty"`
}

type LoginWithSessionResp struct {
	UserID                  string       `json:"userID"`
	Token                   string       `json:"token"`
	AccessToken             string       `json:"accessToken"`
	RefreshToken            string       `json:"refreshToken,omitempty"`
	SessionID               string       `json:"sessionID"`
	Nickname                string       `json:"nickname"`
	TokenVersion            int64        `json:"tokenVersion"`
	AccessTokenExpiresAtMs  int64        `json:"accessTokenExpiresAtMs"`
	RefreshTokenExpiresAtMs int64        `json:"refreshTokenExpiresAtMs,omitempty"`
	ServerTimeMs            int64        `json:"serverTimeMs"`
	ActiveSessions          []SessionDTO `json:"activeSessions,omitempty"`
}

type RefreshTokenReq struct {
	RefreshToken string `json:"refreshToken"`
	DeviceID     string `json:"deviceID"`
	Platform     string `json:"platform"`
	ClientIP     string `json:"clientIP,omitempty"`
}

type RefreshTokenResp struct {
	Token                   string `json:"token"`
	AccessToken             string `json:"accessToken"`
	RefreshToken            string `json:"refreshToken"`
	SessionID               string `json:"sessionID"`
	TokenVersion            int64  `json:"tokenVersion"`
	AccessTokenExpiresAtMs  int64  `json:"accessTokenExpiresAtMs"`
	RefreshTokenExpiresAtMs int64  `json:"refreshTokenExpiresAtMs"`
	ServerTimeMs            int64  `json:"serverTimeMs"`
}

type ValidateAccessTokenReq struct {
	Token string `json:"token"`
}

type ValidateAccessTokenResp struct {
	UserID        string `json:"userID"`
	SessionID     string `json:"sessionID"`
	DeviceID      string `json:"deviceID"`
	Platform      string `json:"platform"`
	PlatformGroup string `json:"platformGroup"`
	TokenVersion  int64  `json:"tokenVersion"`
	AuthEpoch     int64  `json:"authEpoch"`
}

type LogoutSessionReq struct {
	UserID    string `json:"userID"`
	SessionID string `json:"sessionID,omitempty"`
}

type LogoutSessionResp struct {
	Revoked bool `json:"revoked"`
}

type ListUserSessionsReq struct {
	UserID           string `json:"userID"`
	CurrentSessionID string `json:"currentSessionID,omitempty"`
}

type ListUserSessionsResp struct {
	Sessions []SessionDTO `json:"sessions"`
}

type RevokeSessionReq struct {
	UserID           string `json:"userID"`
	TargetSessionID  string `json:"sessionID"`
	CurrentSessionID string `json:"currentSessionID,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

type RevokeSessionResp struct {
	Revoked bool `json:"revoked"`
}

type RevokeAllUserSessionsReq struct {
	UserID    string `json:"userID"`
	Reason    string `json:"reason,omitempty"`
	BumpEpoch bool   `json:"bumpEpoch,omitempty"`
}

type RevokeAllUserSessionsResp struct {
	KickedSessions int `json:"kickedSessions"`
}

type SetUserAccountStatusReq struct {
	UserID string `json:"userID"`
	Status int32  `json:"status"`
	Reason string `json:"reason,omitempty"`
}

type SetUserAccountStatusResp struct {
	Updated        bool `json:"updated"`
	KickedSessions int  `json:"kickedSessions"`
}

type AckSessionVersionReq struct {
	SessionID    string `json:"sessionID"`
	TokenVersion int64  `json:"tokenVersion"`
}

type AckSessionVersionResp struct {
	Ok bool `json:"ok"`
}

type SessionAuthServiceServer interface {
	ChangePassword(context.Context, *ChangePasswordReq) (*ChangePasswordResp, error)
	LoginWithSession(context.Context, *LoginWithSessionReq) (*LoginWithSessionResp, error)
	RefreshToken(context.Context, *RefreshTokenReq) (*RefreshTokenResp, error)
	ValidateAccessToken(context.Context, *ValidateAccessTokenReq) (*ValidateAccessTokenResp, error)
	LogoutSession(context.Context, *LogoutSessionReq) (*LogoutSessionResp, error)
	ListUserSessions(context.Context, *ListUserSessionsReq) (*ListUserSessionsResp, error)
	RevokeSession(context.Context, *RevokeSessionReq) (*RevokeSessionResp, error)
	RevokeAllUserSessions(context.Context, *RevokeAllUserSessionsReq) (*RevokeAllUserSessionsResp, error)
	SetUserAccountStatus(context.Context, *SetUserAccountStatusReq) (*SetUserAccountStatusResp, error)
	AckSessionVersion(context.Context, *AckSessionVersionReq) (*AckSessionVersionResp, error)
}

type SessionAuthServiceClient interface {
	ChangePassword(context.Context, *ChangePasswordReq, ...grpc.CallOption) (*ChangePasswordResp, error)
	LoginWithSession(ctx context.Context, req *LoginWithSessionReq, opts ...grpc.CallOption) (*LoginWithSessionResp, error)
	RefreshToken(ctx context.Context, req *RefreshTokenReq, opts ...grpc.CallOption) (*RefreshTokenResp, error)
	ValidateAccessToken(ctx context.Context, req *ValidateAccessTokenReq, opts ...grpc.CallOption) (*ValidateAccessTokenResp, error)
	LogoutSession(ctx context.Context, req *LogoutSessionReq, opts ...grpc.CallOption) (*LogoutSessionResp, error)
	ListUserSessions(ctx context.Context, req *ListUserSessionsReq, opts ...grpc.CallOption) (*ListUserSessionsResp, error)
	RevokeSession(ctx context.Context, req *RevokeSessionReq, opts ...grpc.CallOption) (*RevokeSessionResp, error)
	RevokeAllUserSessions(ctx context.Context, req *RevokeAllUserSessionsReq, opts ...grpc.CallOption) (*RevokeAllUserSessionsResp, error)
	SetUserAccountStatus(ctx context.Context, req *SetUserAccountStatusReq, opts ...grpc.CallOption) (*SetUserAccountStatusResp, error)
	AckSessionVersion(ctx context.Context, req *AckSessionVersionReq, opts ...grpc.CallOption) (*AckSessionVersionResp, error)
}

type clientImpl struct {
	cc grpc.ClientConnInterface
}

func NewSessionAuthServiceClient(cc grpc.ClientConnInterface) SessionAuthServiceClient {
	return &clientImpl{cc: cc}
}

func invokeJSON[Req any, Resp any](ctx context.Context, cc grpc.ClientConnInterface, method string, req *Req, opts ...grpc.CallOption) (*Resp, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	in := wrapperspb.Bytes(raw)
	out := new(wrapperspb.BytesValue)
	if err := cc.Invoke(ctx, method, in, out, opts...); err != nil {
		return nil, err
	}
	resp := new(Resp)
	if len(out.Value) > 0 {
		if err := json.Unmarshal(out.Value, resp); err != nil {
			return nil, err
		}
	}
	return resp, nil
}

func makeHandler[Req any, Resp any](fullMethod string, fn func(SessionAuthServiceServer, context.Context, *Req) (*Resp, error)) func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	return func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
		in := new(wrapperspb.BytesValue)
		if err := dec(in); err != nil {
			return nil, err
		}
		handler := func(ctx context.Context, raw any) (any, error) {
			var req Req
			bv := raw.(*wrapperspb.BytesValue)
			if len(bv.Value) > 0 {
				if err := json.Unmarshal(bv.Value, &req); err != nil {
					return nil, err
				}
			}
			resp, err := fn(srv.(SessionAuthServiceServer), ctx, &req)
			if err != nil {
				return nil, err
			}
			encoded, err := json.Marshal(resp)
			if err != nil {
				return nil, err
			}
			return wrapperspb.Bytes(encoded), nil
		}
		if interceptor == nil {
			return handler(ctx, in)
		}
		info := &grpc.UnaryServerInfo{Server: srv, FullMethod: fullMethod}
		return interceptor(ctx, in, info, handler)
	}
}

func (c *clientImpl) LoginWithSession(ctx context.Context, req *LoginWithSessionReq, opts ...grpc.CallOption) (*LoginWithSessionResp, error) {
	return invokeJSON[LoginWithSessionReq, LoginWithSessionResp](ctx, c.cc, methodLoginWithSession, req, opts...)
}
func (c *clientImpl) ChangePassword(ctx context.Context, req *ChangePasswordReq, opts ...grpc.CallOption) (*ChangePasswordResp, error) {
	return invokeJSON[ChangePasswordReq, ChangePasswordResp](ctx, c.cc, methodChangePassword, req, opts...)
}
func (c *clientImpl) RefreshToken(ctx context.Context, req *RefreshTokenReq, opts ...grpc.CallOption) (*RefreshTokenResp, error) {
	return invokeJSON[RefreshTokenReq, RefreshTokenResp](ctx, c.cc, methodRefreshToken, req, opts...)
}
func (c *clientImpl) ValidateAccessToken(ctx context.Context, req *ValidateAccessTokenReq, opts ...grpc.CallOption) (*ValidateAccessTokenResp, error) {
	return invokeJSON[ValidateAccessTokenReq, ValidateAccessTokenResp](ctx, c.cc, methodValidateAccessToken, req, opts...)
}
func (c *clientImpl) LogoutSession(ctx context.Context, req *LogoutSessionReq, opts ...grpc.CallOption) (*LogoutSessionResp, error) {
	return invokeJSON[LogoutSessionReq, LogoutSessionResp](ctx, c.cc, methodLogoutSession, req, opts...)
}
func (c *clientImpl) ListUserSessions(ctx context.Context, req *ListUserSessionsReq, opts ...grpc.CallOption) (*ListUserSessionsResp, error) {
	return invokeJSON[ListUserSessionsReq, ListUserSessionsResp](ctx, c.cc, methodListUserSessions, req, opts...)
}
func (c *clientImpl) RevokeSession(ctx context.Context, req *RevokeSessionReq, opts ...grpc.CallOption) (*RevokeSessionResp, error) {
	return invokeJSON[RevokeSessionReq, RevokeSessionResp](ctx, c.cc, methodRevokeSession, req, opts...)
}
func (c *clientImpl) RevokeAllUserSessions(ctx context.Context, req *RevokeAllUserSessionsReq, opts ...grpc.CallOption) (*RevokeAllUserSessionsResp, error) {
	return invokeJSON[RevokeAllUserSessionsReq, RevokeAllUserSessionsResp](ctx, c.cc, methodRevokeAllUserSessions, req, opts...)
}
func (c *clientImpl) SetUserAccountStatus(ctx context.Context, req *SetUserAccountStatusReq, opts ...grpc.CallOption) (*SetUserAccountStatusResp, error) {
	return invokeJSON[SetUserAccountStatusReq, SetUserAccountStatusResp](ctx, c.cc, methodSetUserAccountStatus, req, opts...)
}
func (c *clientImpl) AckSessionVersion(ctx context.Context, req *AckSessionVersionReq, opts ...grpc.CallOption) (*AckSessionVersionResp, error) {
	return invokeJSON[AckSessionVersionReq, AckSessionVersionResp](ctx, c.cc, methodAckSessionVersion, req, opts...)
}

func RegisterSessionAuthServiceServer(s grpc.ServiceRegistrar, srv SessionAuthServiceServer) {
	s.RegisterService(&serviceDesc, srv)
}

var serviceDesc = grpc.ServiceDesc{
	ServiceName: serviceName,
	HandlerType: (*SessionAuthServiceServer)(nil),
	Methods: []grpc.MethodDesc{
		{MethodName: "LoginWithSession", Handler: makeHandler(methodLoginWithSession, SessionAuthServiceServer.LoginWithSession)},
		{MethodName: "ChangePassword", Handler: makeHandler(methodChangePassword, SessionAuthServiceServer.ChangePassword)},
		{MethodName: "RefreshToken", Handler: makeHandler(methodRefreshToken, SessionAuthServiceServer.RefreshToken)},
		{MethodName: "ValidateAccessToken", Handler: makeHandler(methodValidateAccessToken, SessionAuthServiceServer.ValidateAccessToken)},
		{MethodName: "LogoutSession", Handler: makeHandler(methodLogoutSession, SessionAuthServiceServer.LogoutSession)},
		{MethodName: "ListUserSessions", Handler: makeHandler(methodListUserSessions, SessionAuthServiceServer.ListUserSessions)},
		{MethodName: "RevokeSession", Handler: makeHandler(methodRevokeSession, SessionAuthServiceServer.RevokeSession)},
		{MethodName: "RevokeAllUserSessions", Handler: makeHandler(methodRevokeAllUserSessions, SessionAuthServiceServer.RevokeAllUserSessions)},
		{MethodName: "SetUserAccountStatus", Handler: makeHandler(methodSetUserAccountStatus, SessionAuthServiceServer.SetUserAccountStatus)},
		{MethodName: "AckSessionVersion", Handler: makeHandler(methodAckSessionVersion, SessionAuthServiceServer.AckSessionVersion)},
	},
	Streams:  []grpc.StreamDesc{},
	Metadata: "openmeeting/user/session_auth.proto",
}
