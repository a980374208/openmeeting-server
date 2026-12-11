package mw

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestIPRateLimiterMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Unix(1700000000, 0)
	limiter := NewIPRateLimiter(2, time.Minute)
	limiter.nowFn = func() time.Time { return now }

	r := gin.New()
	r.POST("/login", limiter.Middleware(), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/login", nil)
		req.RemoteAddr = "192.0.2.10:12345"
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("attempt %d got status %d, want 200", i, w.Code)
		}
	}

	// Third request within same window from same IP must be throttled.
	req3 := httptest.NewRequest(http.MethodPost, "/login", nil)
	req3.RemoteAddr = "192.0.2.10:12345"
	w3 := httptest.NewRecorder()
	r.ServeHTTP(w3, req3)
	if w3.Code != http.StatusTooManyRequests {
		t.Fatalf("3rd attempt got status %d, want 429", w3.Code)
	}

	// Different IP remains allowed.
	reqOther := httptest.NewRequest(http.MethodPost, "/login", nil)
	reqOther.RemoteAddr = "192.0.2.11:12345"
	wOther := httptest.NewRecorder()
	r.ServeHTTP(wOther, reqOther)
	if wOther.Code != http.StatusOK {
		t.Fatalf("other IP got status %d, want 200", wOther.Code)
	}

	// After window advances, original IP resets.
	now = now.Add(time.Minute)
	reqReset := httptest.NewRequest(http.MethodPost, "/login", nil)
	reqReset.RemoteAddr = "192.0.2.10:12345"
	wReset := httptest.NewRecorder()
	r.ServeHTTP(wReset, reqReset)
	if wReset.Code != http.StatusOK {
		t.Fatalf("reset attempt got status %d, want 200", wReset.Code)
	}
}

func TestIPRateLimiterCapacityCapFailClosed(t *testing.T) {
	now := time.Unix(1700000000, 0)
	limiter := NewIPRateLimiter(5, time.Minute)
	limiter.nowFn = func() time.Time { return now }

	limiter.mu.Lock()
	for i := 0; i < defaultMaxRateBuckets; i++ {
		limiter.buckets[strconv.Itoa(i)] = rateBucket{
			count:   1,
			resetAt: now.Add(30 * time.Second),
		}
	}
	limiter.mu.Unlock()

	if limiter.Allow("198.51.100.99") {
		t.Fatalf("expected new IP rejected when active bucket capacity %d is full", defaultMaxRateBuckets)
	}
}
