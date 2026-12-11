package mw

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	goredis "github.com/redis/go-redis/v9"
)

const defaultMaxRateBuckets = 65536

var luaRateLimitIncr = goredis.NewScript(`
local c = redis.call("INCR", KEYS[1])
if c == 1 or redis.call("PTTL", KEYS[1]) < 0 then
    redis.call("PEXPIRE", KEYS[1], ARGV[1])
end
return c
`)

type rateBucket struct {
	count   int
	resetAt time.Time
}

type IPRateLimiter struct {
	limit      int
	window     time.Duration
	maxBuckets int
	nowFn      func() time.Time
	mu         sync.Mutex
	buckets    map[string]rateBucket
	ops        int
}

func NewIPRateLimiter(limit int, window time.Duration) *IPRateLimiter {
	if limit <= 0 {
		limit = 1
	}
	if window <= 0 {
		window = time.Minute
	}
	return &IPRateLimiter{
		limit:      limit,
		window:     window,
		maxBuckets: defaultMaxRateBuckets,
		nowFn:      time.Now,
		buckets:    make(map[string]rateBucket),
	}
}

func (l *IPRateLimiter) Allow(key string) bool {
	if key == "" {
		key = "unknown"
	}
	now := l.nowFn()
	l.mu.Lock()
	defer l.mu.Unlock()

	l.ops++
	if l.ops%256 == 0 {
		for k, b := range l.buckets {
			if !now.Before(b.resetAt) {
				delete(l.buckets, k)
			}
		}
	}

	b, ok := l.buckets[key]
	if !ok || !now.Before(b.resetAt) {
		if !ok && l.maxBuckets > 0 && len(l.buckets) >= l.maxBuckets {
			for k, entry := range l.buckets {
				if !now.Before(entry.resetAt) {
					delete(l.buckets, k)
				}
			}
			if len(l.buckets) >= l.maxBuckets {
				return false
			}
		}
		l.buckets[key] = rateBucket{count: 1, resetAt: now.Add(l.window)}
		return true
	}
	if b.count >= l.limit {
		return false
	}
	b.count++
	l.buckets[key] = b
	return true
}

func (l *IPRateLimiter) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		key := strings.TrimSpace(c.ClientIP())
		if key == "" {
			key = strings.TrimSpace(c.Request.RemoteAddr)
		}
		if !l.Allow(key) {
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"errCode": http.StatusTooManyRequests,
				"errMsg":  "too many requests, please try again later",
			})
			return
		}
		c.Next()
	}
}

// DualBucketLimiter enforces fine-grained per-key (device/account) limits alongside
// high-headroom per-IP NAT limits backed by Redis when available (falling back in-memory).
type DualBucketLimiter struct {
	rdb        goredis.UniversalClient
	prefix     string
	keyLimit   int
	ipLimit    int
	window     time.Duration
	keyLocal   *IPRateLimiter
	ipLocal    *IPRateLimiter
}

func NewDualBucketLimiter(rdb goredis.UniversalClient, prefix string, keyLimit, ipLimit int, window time.Duration) *DualBucketLimiter {
	return &DualBucketLimiter{
		rdb:      rdb,
		prefix:   prefix,
		keyLimit: keyLimit,
		ipLimit:  ipLimit,
		window:   window,
		keyLocal: NewIPRateLimiter(keyLimit, window),
		ipLocal:  NewIPRateLimiter(ipLimit, window),
	}
}

func (d *DualBucketLimiter) allowBucket(ctx context.Context, kind, id string, limit int, local *IPRateLimiter) bool {
	if limit <= 0 || id == "" {
		return true
	}
	if d.rdb != nil {
		key := "om:rl:" + d.prefix + ":" + kind + ":" + id
		ttlMs := d.window.Milliseconds()
		if ttlMs <= 0 {
			ttlMs = 60_000
		}
		cnt, err := luaRateLimitIncr.Run(ctx, d.rdb, []string{key}, ttlMs).Int64()
		if err == nil {
			return cnt <= int64(limit)
		}
	}
	return local.Allow(id)
}

func (d *DualBucketLimiter) Allow(ctx context.Context, fineKey, clientIP string) bool {
	if fineKey != "" && !d.allowBucket(ctx, "k", fineKey, d.keyLimit, d.keyLocal) {
		return false
	}
	ip := strings.TrimSpace(clientIP)
	if ip == "" {
		ip = "unknown"
	}
	return d.allowBucket(ctx, "ip", ip, d.ipLimit, d.ipLocal)
}
