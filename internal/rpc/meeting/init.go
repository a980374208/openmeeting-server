package meeting

import (
	"context"
	"sync"
	"github.com/openimsdk/openmeeting-server/pkg/agentrpc"
	"github.com/openimsdk/openmeeting-server/pkg/callrpc"
	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	appcfg "github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/cache/redis"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/controller"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/database"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/database/mgo"
	"github.com/openimsdk/openmeeting-server/pkg/contactrpc"
	"github.com/openimsdk/openmeeting-server/pkg/events"
	"github.com/openimsdk/openmeeting-server/pkg/push"
	"github.com/openimsdk/openmeeting-server/pkg/rpcclient"
	"github.com/openimsdk/openmeeting-server/pkg/rtc"
	"github.com/openimsdk/openmeeting-server/pkg/rtc/livekit"
	userfind "github.com/openimsdk/openmeeting-server/pkg/user"
	pbmeeting "github.com/openimsdk/protocol/openmeeting/meeting"
	"github.com/openimsdk/tools/db/mongoutil"
	"github.com/openimsdk/tools/db/redisutil"
	registry "github.com/openimsdk/tools/discovery"
	"github.com/openimsdk/tools/log"
	goredis "github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

type meetingServer struct {
	meetingStorageHandler controller.Meeting
	RegisterCenter        registry.SvcDiscoveryRegistry
	meetingRtc            rtc.MeetingRtc
	config                *Config
	userRpc               *rpcclient.User
	contactRpc            contactrpc.ContactDirectoryServiceClient
	rdb                   goredis.UniversalClient
	eventHub              *events.Hub
	pushTokenStore        database.PushTokenStore
	pushDispatcher        *push.Dispatcher
	agentLockMu           sync.Mutex
	agentRoomLocks        map[string]*keyedMutexEntry
	agentPendingClaims    map[string]pendingAgentClaim
}

type Config struct {
	Rpc       config.Meeting
	Redis     config.Redis
	Mongo     config.Mongo
	Discovery config.Discovery
	Share     config.Share
	Rtc       config.RTC
}

func Start(ctx context.Context, config *Config, client registry.SvcDiscoveryRegistry, server *grpc.Server) error {
	mgoCli, err := mongoutil.NewMongoDB(ctx, config.Mongo.Build())
	if err != nil {
		return err
	}
	rdb, err := redisutil.NewRedisClient(ctx, config.Redis.Build())
	if err != nil {
		return err
	}

	meetingDB, err := mgo.NewMeetingMongo(mgoCli.GetDB())
	if err != nil {
		return err
	}
	pushTokenStore, err := mgo.NewPushTokenMongo(mgoCli.GetDB())
	if err != nil {
		return err
	}
	pushDispatcher, pErr := push.NewDispatcher(config.Rpc.Push, pushTokenStore)
	if pErr != nil {
		log.ZWarn(ctx, "push dispatcher init failed; degrading to disabled push", pErr)
		pushDispatcher, _ = push.NewDispatcher(appcfg.PushConfig{}, pushTokenStore)
	}
	meetingCache := redis.NewMeeting(rdb, meetingDB, redis.GetDefaultOpt())
	database := controller.NewMeeting(meetingDB, meetingCache, mgoCli.GetTx())
	meetingRtc := livekit.NewLiveKit(&config.Rtc)

	user := userfind.NewMeeting(client, config.Share.RpcRegisterName.User)
	contactClient := userfind.NewContactDirectoryClient(client, config.Share.RpcRegisterName.User)

	// init rpc client here
	userRpc := rpcclient.NewUser(user)

	u := &meetingServer{
		meetingStorageHandler: database,
		RegisterCenter:        client,
		config:                config,
		meetingRtc:            meetingRtc,
		userRpc:               userRpc,
		contactRpc:            contactClient,
		rdb:                   rdb,
		eventHub:              events.NewHub(rdb),
		pushTokenStore:        pushTokenStore,
		pushDispatcher:        pushDispatcher,
		agentRoomLocks:        make(map[string]*keyedMutexEntry),
		agentPendingClaims:    make(map[string]pendingAgentClaim),
	}
	pbmeeting.RegisterMeetingServiceServer(server, u)
	agentrpc.RegisterAgentTokenServiceServer(server, u)
	callrpc.RegisterCallSignalingServiceServer(server, u)
	return nil
}
