package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/secrets"
	redis "github.com/redis/go-redis/v9"
)

// RedisStore keeps the counters in Redis, shared by every gateway that uses
// the same Redis. Each operation is one Lua script (the plugin's), so it is
// atomic across gateways.
type RedisStore struct {
	client           *redis.Client
	slidingWindowLua *redis.Script
	incrIfBelowLua   *redis.Script
	decrCounterLua   *redis.Script
}

// incrIfBelowLuaScript: KEYS[1] counter; ARGV limit, now, ttl seconds.
// Returns {count before, 1 if incremented}.
const incrIfBelowLuaScript = `
local data = redis.call('GET', KEYS[1])
local count = 0
if data then
    local state = cjson.decode(data)
    count = tonumber(state.c) or 0
end

local limit = tonumber(ARGV[1])
local now = tonumber(ARGV[2])
local ttl_sec = tonumber(ARGV[3])

if count >= limit then
    return {count, 0}
end

count = count + 1
local new_state = cjson.encode({c = count, u = now})
redis.call('SET', KEYS[1], new_state, 'EX', ttl_sec)
return {count - 1, 1}
`

// decrCounterLuaScript: KEYS[1] counter; ARGV now, ttl seconds. Returns the
// new count, floored at 0.
const decrCounterLuaScript = `
local data = redis.call('GET', KEYS[1])
local count = 0
if data then
    local state = cjson.decode(data)
    count = tonumber(state.c) or 0
end

local now = tonumber(ARGV[1])
local ttl_sec = tonumber(ARGV[2])

count = count - 1
if count < 0 then count = 0 end

local new_state = cjson.encode({c = count, u = now})
redis.call('SET', KEYS[1], new_state, 'EX', ttl_sec)
return count
`

// slidingWindowLuaScript: KEYS current and previous bucket; ARGV window
// seconds, now, increment (0 reads only), ttl seconds. Returns the sliding
// window count before the increment.
const slidingWindowLuaScript = `
local cur_data = redis.call('GET', KEYS[1])
local prev_data = redis.call('GET', KEYS[2])

local cur_count = 0
local prev_count = 0

if cur_data then
    local cur = cjson.decode(cur_data)
    cur_count = tonumber(cur.c) or 0
end
if prev_data then
    local prev = cjson.decode(prev_data)
    prev_count = tonumber(prev.c) or 0
end

local W = tonumber(ARGV[1])
local now = tonumber(ARGV[2])
local delta = tonumber(ARGV[3])
local ttl_sec = tonumber(ARGV[4])

local current_start = now - (now % W)
local elapsed = now - current_start
if elapsed < 0 then elapsed = 0 end

local weight_prev = 0
if elapsed < W then
    weight_prev = (W - elapsed) / W
end
local effective = math.floor(prev_count * weight_prev) + cur_count

if delta ~= 0 then
    cur_count = cur_count + delta
    local state = cjson.encode({c = cur_count, u = now})
    redis.call('SET', KEYS[1], state, 'EX', ttl_sec)
end

return effective
`

// redisOptions parses redisURL and applies password, which overrides any
// password in the URL. The password, from the setting or the URL, arrives
// resolved: the hub resolves $SECRET/ and allowed $ENV/ references into the
// snapshot, so one still a reference, or the hub's refused-credential marker,
// is refused and never sent to Redis. Errors never include the URL, as it may carry credentials.
func redisOptions(redisURL, password string) (*redis.Options, error) {
	opt, err := redis.ParseURL(redisURL)
	if err != nil {
		// url.Error's message repeats the whole URL; its cause does not.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("invalid redis URL: %w", err)
	}
	if password != "" {
		opt.Password = password
	}
	// Checked after the override, so a reference or refused marker in the
	// URL's own password is refused as well.
	if err := secrets.CheckCredential(opt.Password); err != nil {
		return nil, fmt.Errorf("redis_password: %w", err)
	}
	return opt, nil
}

// NewRedisStore connects to Redis and checks the connection. The caller
// decides what an error means (the gateway counts in memory instead).
func NewRedisStore(ctx context.Context, redisURL, password string) (*RedisStore, error) {
	opt, err := redisOptions(redisURL, password)
	if err != nil {
		return nil, err
	}
	client := redis.NewClient(opt)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("redis connection failed: %w", err)
	}
	return &RedisStore{
		client:           client,
		slidingWindowLua: redis.NewScript(slidingWindowLuaScript),
		incrIfBelowLua:   redis.NewScript(incrIfBelowLuaScript),
		decrCounterLua:   redis.NewScript(decrCounterLuaScript),
	}, nil
}

// ttlSeconds is a TTL for Redis' EX, at least 1.
func ttlSeconds(ttl time.Duration) int {
	if s := int(ttl.Seconds()); s >= 1 {
		return s
	}
	return 1
}

// scriptErr wraps a script failure. A runtime error inside the script can
// only come from a counter it cannot read (cjson failing to decode it, or a
// value that is not a counter object), so it is reported as
// ErrCorruptCounter, like the memory store's.
func scriptErr(op string, keys []string, err error) error {
	var rerr redis.Error
	if errors.As(err, &rerr) && strings.Contains(rerr.Error(), "user_script") {
		return fmt.Errorf("%w %q: %v", ErrCorruptCounter, keys, err)
	}
	return fmt.Errorf("%s: %w", op, err)
}

// EvalSlidingWindow implements Store.
func (s *RedisStore) EvalSlidingWindow(ctx context.Context, currentKey, previousKey string, windowSeconds int, nowUnix int64, incrDelta int, ttl time.Duration) (int, error) {
	keys := []string{currentKey, previousKey}
	n, err := s.slidingWindowLua.Run(ctx, s.client, keys, windowSeconds, nowUnix, incrDelta, ttlSeconds(ttl)).Int()
	if err != nil {
		return 0, scriptErr("sliding window script", keys, err)
	}
	return n, nil
}

// IncrementIfBelow implements Store.
func (s *RedisStore) IncrementIfBelow(ctx context.Context, key string, limit int, ttl time.Duration) (int, bool, error) {
	keys := []string{key}
	res, err := s.incrIfBelowLua.Run(ctx, s.client, keys, limit, time.Now().Unix(), ttlSeconds(ttl)).Int64Slice()
	if err != nil {
		return 0, false, scriptErr("increment script", keys, err)
	}
	if len(res) != 2 {
		return 0, false, fmt.Errorf("increment script: unexpected result %v", res)
	}
	return int(res[0]), res[1] == 1, nil
}

// DecrementCounter implements Store.
func (s *RedisStore) DecrementCounter(ctx context.Context, key string, ttl time.Duration) (int, error) {
	keys := []string{key}
	n, err := s.decrCounterLua.Run(ctx, s.client, keys, time.Now().Unix(), ttlSeconds(ttl)).Int()
	if err != nil {
		return 0, scriptErr("decrement script", keys, err)
	}
	return n, nil
}

// Close closes the Redis client's connection pool.
func (s *RedisStore) Close() error {
	return s.client.Close()
}
