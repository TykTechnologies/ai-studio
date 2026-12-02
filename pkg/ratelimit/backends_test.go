package ratelimit

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/containers"
	redis "github.com/redis/go-redis/v9"
)

// The Redis tests share one testinfra Redis container, started by the first
// test that needs it. They are skipped in -short mode, unless
// RATELIMIT_E2E_REQUIRED is set (the Go Postgres Tests job): there a skip
// would pass for a test that never ran, and a missing Docker or container
// fails them.
var (
	redisOnce      sync.Once
	redisContainer *containers.RedisContainer
	redisErr       error
	redisDB        int
	redisDBMu      sync.Mutex
)

func TestMain(m *testing.M) {
	code := m.Run()
	if redisContainer != nil {
		_ = redisContainer.Close(context.Background())
	}
	os.Exit(code)
}

// requireRedis skips a test that needs a Redis container in -short mode,
// or fails it when RATELIMIT_E2E_REQUIRED is set.
func requireRedis(t *testing.T) {
	t.Helper()
	if !testing.Short() {
		return
	}
	if os.Getenv("RATELIMIT_E2E_REQUIRED") != "" {
		t.Fatal("RATELIMIT_E2E_REQUIRED is set: the Redis tests must not run with -short")
	}
	t.Skip("Redis tests need a container; skipped in -short mode")
}

// redisURL returns the URL of the next of the container's 16 databases,
// flushed. The tests do not run in parallel.
func redisURL(t *testing.T) string {
	t.Helper()
	requireRedis(t)
	redisOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		redisContainer, redisErr = containers.NewRedisContainer(ctx, nil)
	})
	if redisErr != nil {
		t.Fatalf("start Redis container: %v", redisErr)
	}
	redisDBMu.Lock()
	db := redisDB % 16
	redisDB++
	redisDBMu.Unlock()
	url := fmt.Sprintf("redis://%s/%d", redisContainer.Addr(), db)
	opt, _ := redis.ParseURL(url)
	c := redis.NewClient(opt)
	defer c.Close()
	if err := c.FlushDB(context.Background()).Err(); err != nil {
		t.Fatalf("flush Redis db %d: %v", db, err)
	}
	return url
}

// backend is a store under test with a way to corrupt one of its counters.
type backend struct {
	name    string
	store   Store
	corrupt func(t *testing.T, key string)
}

func memoryBackend(t *testing.T) backend {
	s := NewMemoryStore()
	t.Cleanup(func() { _ = s.Close() })
	return backend{name: "memory", store: s, corrupt: func(t *testing.T, key string) {
		sh := &s.shards[s.shard(key)]
		sh.mu.Lock()
		sh.entries[key] = memoryEntry{value: []byte("{not json"), expires: time.Now().Add(time.Hour)}
		sh.mu.Unlock()
	}}
}

func redisBackend(t *testing.T) backend {
	url := redisURL(t)
	s, err := NewRedisStore(context.Background(), url, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return backend{name: "redis", store: s, corrupt: func(t *testing.T, key string) {
		if err := s.client.Set(context.Background(), key, "{not json", time.Hour).Err(); err != nil {
			t.Fatal(err)
		}
	}}
}

// eachBackend runs f against the memory store and against Redis.
func eachBackend(t *testing.T, f func(t *testing.T, b backend)) {
	t.Run("memory", func(t *testing.T) { f(t, memoryBackend(t)) })
	t.Run("redis", func(t *testing.T) { f(t, redisBackend(t)) })
}

// newRedisWithPassword starts a separate Redis that requires password.
func newRedisWithPassword(ctx context.Context, password string) (*containers.RedisContainer, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return containers.NewRedisContainer(ctx, &containers.RedisConfig{Password: password})
}
