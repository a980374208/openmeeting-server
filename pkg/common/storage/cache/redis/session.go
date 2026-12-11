package redis

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common/cachekey"
	"github.com/openimsdk/openmeeting-server/pkg/common/storage/cache"
	"github.com/openimsdk/tools/errs"
	goredis "github.com/redis/go-redis/v9"
)

var luaReleaseRefreshLock = goredis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
    return redis.call("DEL", KEYS[1])
end
return 0
`)

type Session struct {
	rdb      goredis.UniversalClient
	aeadKeys [][32]byte
}

func NewSession(rdb goredis.UniversalClient, tokenSecret string, previous ...string) cache.Session {
	s := &Session{rdb: rdb}
	for _, secret := range append([]string{tokenSecret}, previous...) {
		s.aeadKeys = append(s.aeadKeys, sha256.Sum256([]byte(secret+":om-refresh-grace-v1")))
	}
	return s
}

func (s *Session) SetSessionCache(ctx context.Context, sessionID string, entry *cache.SessionCacheEntry, ttl time.Duration) error {
	if s == nil || s.rdb == nil || sessionID == "" || entry == nil {
		return nil
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return errs.Wrap(err)
	}
	return errs.Wrap(s.rdb.Set(ctx, cachekey.GetSessionKey(sessionID), raw, ttl).Err())
}

func (s *Session) SetUserEpochCache(ctx context.Context, userID string, entry *cache.UserEpochEntry, ttl time.Duration) error {
	if s == nil || s.rdb == nil || userID == "" || entry == nil {
		return nil
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return errs.Wrap(err)
	}
	return errs.Wrap(s.rdb.Set(ctx, cachekey.GetUserEpochKey(userID), raw, ttl).Err())
}

// GetSessionAndUserEpochDirect reads both hot-path auth records.
func GetSessionAndUserEpochDirect(ctx context.Context, rdb goredis.UniversalClient, sessionID, userID string) (*cache.SessionCacheEntry, *cache.UserEpochEntry, error) {
	if rdb == nil {
		return nil, nil, errs.ErrRecordNotFound.WrapMsg("redis unavailable")
	}
	keys := []string{cachekey.GetSessionKey(sessionID), cachekey.GetUserEpochKey(userID)}
	var vals []any
	var err error
	if _, clustered := rdb.(*goredis.ClusterClient); clustered {
		// Session and user-epoch keys intentionally have independent lifetimes and slots.
		commands, pipeErr := rdb.Pipelined(ctx, func(pipe goredis.Pipeliner) error {
			for _, key := range keys {
				pipe.Get(ctx, key)
			}
			return nil
		})
		if pipeErr != nil && pipeErr != goredis.Nil {
			return nil, nil, errs.Wrap(pipeErr)
		}
		for _, command := range commands {
			value, getErr := command.(*goredis.StringCmd).Result()
			if getErr != nil && getErr != goredis.Nil {
				return nil, nil, errs.Wrap(getErr)
			}
			vals = append(vals, value)
		}
	} else {
		vals, err = rdb.MGet(ctx, keys...).Result()
	}
	if err != nil {
		return nil, nil, errs.Wrap(err)
	}
	var sessOut *cache.SessionCacheEntry
	if len(vals) > 0 && vals[0] != nil {
		if str, ok := vals[0].(string); ok && str != "" {
			var parsed cache.SessionCacheEntry
			if uErr := json.Unmarshal([]byte(str), &parsed); uErr == nil {
				sessOut = &parsed
			}
		}
	}
	var epochOut *cache.UserEpochEntry
	if len(vals) > 1 && vals[1] != nil {
		if str, ok := vals[1].(string); ok && str != "" {
			var parsed cache.UserEpochEntry
			if uErr := json.Unmarshal([]byte(str), &parsed); uErr == nil {
				epochOut = &parsed
			}
		}
	}
	return sessOut, epochOut, nil
}

func (s *Session) sealGrace(plain []byte) (string, error) {
	block, err := aes.NewCipher(s.aeadKeys[0][:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, plain, nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

func (s *Session) openGrace(encoded string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	for _, key := range s.aeadKeys {
		block, err := aes.NewCipher(key[:])
		if err != nil {
			return nil, err
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		ns := gcm.NonceSize()
		if len(raw) <= ns {
			return nil, errors.New("corrupt grace cipher")
		}
		if plain, err := gcm.Open(nil, raw[:ns], raw[ns:], nil); err == nil {
			return plain, nil
		}
	}
	return nil, errors.New("invalid grace cipher")
}

func (s *Session) SaveRefreshGrace(ctx context.Context, prevRtHash string, payload *cache.RefreshGracePayload, ttl time.Duration) error {
	if s == nil || s.rdb == nil || prevRtHash == "" || payload == nil {
		return nil
	}
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return errs.Wrap(err)
	}
	cipherB64, err := s.sealGrace(plain)
	if err != nil {
		return errs.Wrap(err)
	}
	return errs.Wrap(s.rdb.Set(ctx, cachekey.GetRefreshGraceKey(prevRtHash), cipherB64, ttl).Err())
}

func (s *Session) LoadRefreshGrace(ctx context.Context, prevRtHash string) (*cache.RefreshGracePayload, error) {
	if s == nil || s.rdb == nil || prevRtHash == "" {
		return nil, errs.ErrRecordNotFound.WrapMsg("refresh grace miss")
	}
	encoded, err := s.rdb.Get(ctx, cachekey.GetRefreshGraceKey(prevRtHash)).Result()
	if err != nil {
		if errors.Is(err, goredis.Nil) {
			return nil, errs.ErrRecordNotFound.WrapMsg("refresh grace miss")
		}
		return nil, errs.Wrap(err)
	}
	plain, err := s.openGrace(encoded)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	var out cache.RefreshGracePayload
	if err := json.Unmarshal(plain, &out); err != nil {
		return nil, errs.Wrap(err)
	}
	return &out, nil
}

func (s *Session) DeleteRefreshGrace(ctx context.Context, prevRtHash string) error {
	if s == nil || s.rdb == nil || prevRtHash == "" {
		return nil
	}
	return errs.Wrap(s.rdb.Del(ctx, cachekey.GetRefreshGraceKey(prevRtHash)).Err())
}

func (s *Session) AcquireRefreshLock(ctx context.Context, sessionID, lockToken string, ttl time.Duration) (bool, error) {
	if s == nil || s.rdb == nil || sessionID == "" {
		return true, nil
	}
	if ttl <= 0 {
		ttl = 5 * time.Second
	}
	ok, err := s.rdb.SetNX(ctx, cachekey.GetRefreshLockKey(sessionID), lockToken, ttl).Result()
	if err != nil {
		return false, errs.Wrap(err)
	}
	return ok, nil
}

func (s *Session) ReleaseRefreshLock(ctx context.Context, sessionID, lockToken string) error {
	if s == nil || s.rdb == nil || sessionID == "" {
		return nil
	}
	return errs.Wrap(luaReleaseRefreshLock.Run(ctx, s.rdb, []string{cachekey.GetRefreshLockKey(sessionID)}, lockToken).Err())
}
