package livekit

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v4"
	"github.com/google/uuid"
	"github.com/livekit/protocol/auth"
	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/openmeeting-server/pkg/common/servererrs"
	pb "github.com/openimsdk/protocol/openmeeting/meeting"
	"github.com/redis/go-redis/v9"
)

const admissionAttribute = "cohavora.admission"
const blockedAdmission = "blocked:"
const admissionTTL = 30 * 24 * time.Hour

var releaseAdmission = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) end
return 0
`)

type signalAdmission struct {
	redis redis.UniversalClient
	proxy *httputil.ReverseProxy
}

func NewProtectedLiveKit(conf *config.RTC, rdb redis.UniversalClient) (*LiveKit, error) {
	upstream, err := url.Parse(conf.InnerURL)
	if err != nil || upstream.Host == "" || upstream.User != nil || upstream.RawQuery != "" || upstream.Fragment != "" ||
		(upstream.Path != "" && upstream.Path != "/") || conf.ApiKey == "" || conf.ApiSecret == "" || rdb == nil {
		return nil, errors.New("invalid LiveKit admission configuration")
	}
	switch upstream.Scheme {
	case "ws":
		upstream.Scheme = "http"
	case "wss":
		upstream.Scheme = "https"
	case "http", "https":
	default:
		return nil, errors.New("invalid LiveKit upstream scheme")
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = (&net.Dialer{Timeout: 2 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = 3 * time.Second
	transport.ResponseHeaderTimeout = 5 * time.Second
	proxy.Transport = transport
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		http.Error(w, "signaling unavailable", http.StatusBadGateway)
	}
	x := newLiveKit(conf)
	x.admission = &signalAdmission{redis: rdb, proxy: proxy}
	return x, nil
}

func admissionKey(room, identity string) string {
	return fmt.Sprintf("om:lk:admission:%x", sha256.Sum256([]byte(fmt.Sprintf("%d:%s%s", len(room), room, identity))))
}

func (a *signalAdmission) lock(ctx context.Context, key string) (func(), error) {
	key += ":lock"
	owner := uuid.NewString()
	for tries := 0; tries < 30; tries++ {
		ok, err := a.redis.SetNX(ctx, key, owner, 20*time.Second).Result()
		if err != nil {
			return nil, err
		}
		if ok {
			return func() {
				releaseCtx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				_ = releaseAdmission.Run(releaseCtx, a.redis, []string{key}, owner).Err()
			}, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(30 * time.Millisecond):
		}
	}
	return nil, errors.New("room admission is busy")
}

func (x *LiveKit) admissionGeneration(ctx context.Context, room, identity string, invitedVersion *string, snapshot bool) (string, error) {
	if x.admission == nil {
		return "", nil
	}
	key := admissionKey(room, identity)
	unlock, err := x.admission.lock(ctx, key)
	if err != nil {
		return "", err
	}
	defer unlock()
	value, err := x.admission.redis.Get(ctx, key).Result()
	if err != nil && err != redis.Nil {
		return "", err
	}
	if invitedVersion != nil && value != *invitedVersion {
		return "", servererrs.ErrMeetingAuthCheck.WrapMsg("invitation no longer current")
	}
	blocked := strings.HasPrefix(value, blockedAdmission)
	if snapshot && blocked {
		return value, nil
	}
	if blocked && invitedVersion == nil {
		return "", servererrs.ErrMeetingAuthCheck.WrapMsg("participant requires a new invitation")
	}
	if value == "" || blocked {
		value = uuid.NewString()
	}
	if err := x.admission.redis.Set(ctx, key, value, admissionTTL).Err(); err != nil {
		return "", err
	}
	return value, nil
}

func (x *LiveKit) KickParticipant(ctx context.Context, room, identity string) error {
	if x.admission == nil {
		return x.RemoveParticipant(ctx, room, identity)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	key := admissionKey(room, identity)
	unlock, err := x.admission.lock(ctx, key)
	if err != nil {
		return err
	}
	defer unlock()
	if err := x.admission.redis.Set(ctx, key, blockedAdmission+uuid.NewString(), admissionTTL).Err(); err != nil {
		return err
	}
	return x.RemoveParticipant(ctx, room, identity)
}

func (x *LiveKit) GetInvitedJoinToken(ctx context.Context, room, identity string, metadata *pb.ParticipantMetaData, version string) (string, string, error) {
	return x.getJoinToken(ctx, room, identity, metadata, false, &version)
}

func (x *LiveKit) InvitationAdmissionVersion(ctx context.Context, room, identity string) (string, error) {
	return x.admissionGeneration(ctx, room, identity, nil, true)
}

type signalClaims struct {
	jwt.RegisteredClaims
	Video      *auth.VideoGrant  `json:"video"`
	Name       string            `json:"name,omitempty"`
	Metadata   string            `json:"metadata,omitempty"`
	Attributes map[string]string `json:"attributes,omitempty"`
}

func (x *LiveKit) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	validate := r.URL.Path == "/rtc/validate" || r.URL.Path == "/rtc/v1/validate"
	v1 := r.URL.Path == "/rtc/v1" || r.URL.Path == "/rtc/v1/validate"
	if validate && r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", http.MethodGet)
		w.Header().Set("Access-Control-Allow-Headers", "Authorization")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet || (r.URL.Path != "/rtc" && !v1 && !validate) || r.URL.Query().Has("publish") {
		http.NotFound(w, r)
		return
	}
	raw := r.URL.Query().Get("access_token")
	if header := r.Header.Get("Authorization"); header != "" {
		var ok bool
		raw, ok = strings.CutPrefix(header, "Bearer ")
		if !ok {
			http.Error(w, "invalid signaling ticket", http.StatusUnauthorized)
			return
		}
	}
	var claims signalClaims
	parsed, err := jwt.ParseWithClaims(raw, &claims, func(_ *jwt.Token) (any, error) { return []byte(x.conf.ApiSecret), nil }, jwt.WithValidMethods([]string{"HS256"}))
	if err != nil || !parsed.Valid || claims.Issuer != x.conf.ApiKey || claims.ExpiresAt == nil || claims.Subject == "" ||
		claims.Video == nil || !claims.Video.RoomJoin || claims.Video.Room == "" || claims.Attributes[admissionAttribute] == "" {
		http.Error(w, "invalid signaling ticket", http.StatusUnauthorized)
		return
	}
	// LiveKit v1 can merge attributes from a wrapped join request. For
	// participants allowed to edit attributes, keep signaling on v0 and omit
	// client-supplied attributes so the signed generation governs admission.
	if claims.Video.GetCanUpdateOwnMetadata() && (v1 || r.URL.Query().Has("join_request")) {
		http.NotFound(w, r)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 7*time.Second)
	defer cancel()
	key := admissionKey(claims.Video.Room, claims.Subject)
	unlock, err := x.admission.lock(ctx, key)
	if err != nil {
		http.Error(w, "signaling unavailable", http.StatusServiceUnavailable)
		return
	}

	// Keep the kick serialized through the upstream response, not through the life of the WebSocket.
	locked := true
	release := func() {
		if locked {
			locked = false
			unlock()
		}
	}
	defer release()
	generation, err := x.admission.redis.Get(ctx, key).Result()
	if err != nil && err != redis.Nil {
		http.Error(w, "signaling unavailable", http.StatusServiceUnavailable)
		return
	}
	if generation == "" || strings.HasPrefix(generation, blockedAdmission) || generation != claims.Attributes[admissionAttribute] {
		http.Error(w, "signaling ticket revoked", http.StatusForbidden)
		return
	}
	upstream := *x.admission.proxy
	upstream.ModifyResponse = func(_ *http.Response) error { release(); return nil }
	request := r.Clone(r.Context())
	query := request.URL.Query()
	query.Del("access_token")
	query.Del("attributes")
	request.URL.RawQuery = query.Encode()
	request.Header.Set("Authorization", "Bearer "+raw)
	upstream.ServeHTTP(w, request)
}
