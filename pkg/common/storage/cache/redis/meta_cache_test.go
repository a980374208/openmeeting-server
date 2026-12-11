package redis

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dtm-labs/rockscache"
	goredis "github.com/redis/go-redis/v9"
)

type failingMetaRedis struct {
	goredis.UniversalClient
	err error
}

func (f *failingMetaRedis) EvalSha(_ context.Context, _ string, _ []string, _ ...any) *goredis.Cmd {
	return goredis.NewCmdResult(nil, f.err)
}

func (f *failingMetaRedis) Eval(_ context.Context, _ string, _ []string, _ ...any) *goredis.Cmd {
	return goredis.NewCmdResult(nil, f.err)
}

func TestMetaCacheExecDelReturnsErrorAfterRetries(t *testing.T) {
	rdb := &failingMetaRedis{err: errors.New("redis unavailable")}
	rc := rockscache.NewClient(rdb, GetDefaultOpt())
	m := &metaCacheRedis{
		rcClient:      rc,
		keys:          []string{"USER_INFO:10001"},
		maxRetryTimes: 2,
		retryInterval: time.Millisecond,
	}
	if err := m.ExecDel(context.Background()); err == nil {
		t.Fatalf("expected ExecDel to return error after retry exhaustion")
	}
}
