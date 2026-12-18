package user

import (
	"context"
	"github.com/openimsdk/openmeeting-server/pkg/common/token"
	"github.com/openimsdk/openmeeting-server/pkg/sessionrpc"
	pbuser "github.com/openimsdk/protocol/openmeeting/user"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"
	"net"
	"testing"
	"time"
)

func TestRetiredAuthentication(t *testing.T) {
	s, _, _ := newTestSessionServer()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	signed, _, err := s.tokenVerify.CreateAccessToken(token.AccessClaims{UserID: "10000"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ValidateAccessToken(ctx, &sessionrpc.ValidateAccessTokenReq{Token: signed}); err == nil {
		t.Fatal("accepted sessionless JWT")
	}
	lis := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	pbuser.RegisterUserServer(server, s)
	go server.Serve(lis)
	defer server.Stop()
	cc, err := grpc.NewClient("passthrough:///local", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	for _, name := range []string{"userLogin", "getUserToken", "ClearUserToken", "userLogout", "updateUserPassword"} {
		err := cc.Invoke(ctx, "/openmeeting.user.user/"+name, &emptypb.Empty{}, &emptypb.Empty{})
		if status.Code(err) != codes.Unimplemented {
			t.Errorf("%s returned %v", name, status.Code(err))
		}
	}
	s.sessionStore = nil
	if _, err := s.LoginWithSession(ctx, &sessionrpc.LoginWithSessionReq{Account: "10000", Password: "123456", DeviceID: "test"}); err == nil {
		t.Fatal("issued token without session store")
	}
}
