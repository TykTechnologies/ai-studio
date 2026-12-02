package ratelimit

import (
	"context"
	"errors"
	"hash/fnv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	redis "github.com/redis/go-redis/v9"
)

func TestBucketEpoch(t *testing.T) {
	base := time.Date(2024, 4, 1, 0, 0, 0, 0, time.UTC).Unix()
	if got := bucketEpoch(base+90, 60); got != base+60 {
		t.Errorf("got %d, want %d", got, base+60)
	}
	if got := bucketEpoch(base+120, 60); got != base+120 {
		t.Errorf("aligned: got %d, want %d", got, base+120)
	}
}

func TestSlidingWindowCount(t *testing.T) {
	base := time.Date(2024, 4, 1, 0, 0, 0, 0, time.UTC).Unix()
	tests := []struct {
		name         string
		prev, cur    int
		now          int64
		window, want int
	}{
		// weight = (60-30)/60 = 0.5 → int(100*0.5) + 50
		{"mid window", 100, 50, base + 30, 60, 100},
		{"start of window counts all of previous", 100, 10, base, 60, 110},
		// weight = 1/60 → int(100/60) + 50
		{"end of window", 100, 50, base + 59, 60, 51},
		{"no previous", 0, 42, base + 30, 60, 42},
		{"no current", 100, 0, base + 30, 60, 50},
		// weight = (300-150)/300 = 0.5 → int(200*0.5) + 100
		{"large window", 200, 100, base + 150, 300, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := slidingWindowCount(tt.prev, tt.cur, tt.now, tt.window); got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
}

func TestStore_EvalSlidingWindow(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		ctx := context.Background()
		now := time.Now().Unix()
		// Returns the count before the increment: limit N admits N
		for want := 0; want < 3; want++ {
			n, err := b.store.EvalSlidingWindow(ctx, "cur", "prev", 60, now, 1, time.Minute)
			if err != nil || n != want {
				t.Fatalf("call %d: got %d, %v", want, n, err)
			}
		}
		// A read-only call does not count
		if n, err := b.store.EvalSlidingWindow(ctx, "cur", "prev", 60, now, 0, time.Minute); err != nil || n != 3 {
			t.Fatalf("read: got %d, %v", n, err)
		}
		if n, _ := b.store.EvalSlidingWindow(ctx, "cur", "prev", 60, now, 0, time.Minute); n != 3 {
			t.Fatalf("read again: got %d", n)
		}
		// A token delta
		if _, err := b.store.EvalSlidingWindow(ctx, "cur", "prev", 60, now, 250, time.Minute); err != nil {
			t.Fatal(err)
		}
		if n, _ := b.store.EvalSlidingWindow(ctx, "cur", "prev", 60, now, 0, time.Minute); n != 253 {
			t.Fatalf("after tokens: got %d", n)
		}
	})
}

func TestStore_ConcurrentCounter(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		ctx := context.Background()
		for want := 0; want < 2; want++ {
			n, ok, err := b.store.IncrementIfBelow(ctx, "c", 2, time.Minute)
			if err != nil || !ok || n != want {
				t.Fatalf("increment %d: got %d, %v, %v", want, n, ok, err)
			}
		}
		if n, ok, err := b.store.IncrementIfBelow(ctx, "c", 2, time.Minute); err != nil || ok || n != 2 {
			t.Fatalf("at the limit: got %d, %v, %v", n, ok, err)
		}
		for _, want := range []int{1, 0, 0} { // floors at 0
			if n, err := b.store.DecrementCounter(ctx, "c", time.Minute); err != nil || n != want {
				t.Fatalf("decrement: got %d, %v; want %d", n, err, want)
			}
		}
	})
}

// Many goroutines racing for slots: exactly the limit get one.
func TestStore_IncrementIfBelowIsAtomic(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		var allowed atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 50; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, ok, err := b.store.IncrementIfBelow(context.Background(), "race", 10, time.Minute)
				if err != nil {
					t.Error(err)
				}
				if ok {
					allowed.Add(1)
				}
			}()
		}
		wg.Wait()
		if allowed.Load() != 10 {
			t.Errorf("%d slots taken, want 10", allowed.Load())
		}
	})
}

func TestStore_CorruptCounterIsAStorageError(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		ctx := context.Background()
		b.corrupt(t, "w:cur")
		b.corrupt(t, "conc")

		_, err := b.store.EvalSlidingWindow(ctx, "w:cur", "w:prev", 60, 90, 1, time.Minute)
		assertCorrupt(t, "EvalSlidingWindow", err, "w:cur")
		_, _, err = b.store.IncrementIfBelow(ctx, "conc", 5, time.Minute)
		assertCorrupt(t, "IncrementIfBelow", err, "conc")
		_, err = b.store.DecrementCounter(ctx, "conc", time.Minute)
		assertCorrupt(t, "DecrementCounter", err, "conc")

		// A corrupt counter is not overwritten as if it were zero
		_, err = b.store.EvalSlidingWindow(ctx, "w:cur", "w:prev", 60, 90, 1, time.Minute)
		assertCorrupt(t, "EvalSlidingWindow again", err, "w:cur")

		// Missing keys still read as zero
		if n, err := b.store.EvalSlidingWindow(ctx, "w2:cur", "w2:prev", 60, 90, 1, time.Minute); err != nil || n != 0 {
			t.Errorf("missing counter: %d, %v", n, err)
		}
	})
}

func assertCorrupt(t *testing.T, op string, err error, key string) {
	t.Helper()
	if !errors.Is(err, ErrCorruptCounter) || !strings.Contains(err.Error(), key) {
		t.Errorf("%s: err = %v, want ErrCorruptCounter naming %q", op, err, key)
	}
}

// A store that cannot be reached errors on every operation.
func TestStore_UnreachableIsAStorageError(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		ctx := context.Background()
		_ = b.store.Close() // memory: closed; Redis: its pool is gone
		if _, err := b.store.EvalSlidingWindow(ctx, "a", "b", 60, 90, 1, time.Minute); err == nil {
			t.Error("EvalSlidingWindow: no error")
		}
		if _, _, err := b.store.IncrementIfBelow(ctx, "c", 5, time.Minute); err == nil {
			t.Error("IncrementIfBelow: no error")
		}
		if _, err := b.store.DecrementCounter(ctx, "c", time.Minute); err == nil {
			t.Error("DecrementCounter: no error")
		}
	})
}

// A Redis that stops answering after the store was built.
func TestRedisStore_ServerGoneIsAStorageError(t *testing.T) {
	s := &RedisStore{
		client:           redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1}),
		slidingWindowLua: redis.NewScript(slidingWindowLuaScript),
		incrIfBelowLua:   redis.NewScript(incrIfBelowLuaScript),
		decrCounterLua:   redis.NewScript(decrCounterLuaScript),
	}
	defer s.Close()
	lim := New(s, false)
	res := lim.Evaluate(context.Background(), []Rule{{
		Name: "r", Enabled: true, LimitType: LimitRequests, LimitValue: 5, WindowSeconds: 60,
		Dimensions: []string{DimGlobal}, CounterGroup: "g",
	}}, Request{})
	if res.Decision != StorageUnavailable {
		t.Errorf("decision %v, want StorageUnavailable", res.Decision)
	}
}

// The inline hash is hash/fnv's FNV-1a, so keys keep their shards.
func TestMemoryStore_ShardIsFNV1a(t *testing.T) {
	s := NewMemoryStore()
	defer s.Close()
	for _, key := range []string{"", "a", "rl:c:g:global:_", "rl:w:group-1:requests:60:app_id:42|llm_slug:x:1800000000", strings.Repeat("ü", 100)} {
		h := fnv.New32a()
		_, _ = h.Write([]byte(key))
		if got, want := s.shard(key), int(h.Sum32()%memoryShards); got != want {
			t.Errorf("shard(%q) = %d, want %d", key, got, want)
		}
	}
}

func TestMemoryStore_Expiry(t *testing.T) {
	s := NewMemoryStore()
	defer s.Close()
	now := time.Now()
	s.now = func() time.Time { return now }
	ctx := context.Background()
	if _, _, err := s.IncrementIfBelow(ctx, "c", 5, time.Minute); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if n, _, _ := s.IncrementIfBelow(ctx, "c", 5, time.Minute); n != 0 {
		t.Errorf("an expired counter reads as zero, got %d", n)
	}
	now = now.Add(2 * time.Minute)
	s.removeExpired(now)
	if len(s.shards[s.shard("c")].entries) != 0 {
		t.Error("the sweep did not remove the expired counter")
	}
}

func TestRedisOptions(t *testing.T) {
	opt, err := redisOptions("redis://:urlpass@localhost:6379/0", "")
	if err != nil || opt.Password != "urlpass" {
		t.Errorf("URL password: %v, %v", opt, err)
	}
	opt, err = redisOptions("redis://:urlpass@localhost:6379/0", "setting")
	if err != nil || opt.Password != "setting" {
		t.Errorf("the setting overrides the URL's password: %v, %v", opt, err)
	}
	// A reference or refused marker as the URL's own password is refused too,
	// percent-encoded or not
	for _, u := range []string{
		"redis://:refused-credential-reference@localhost:6379/0",
		"redis://:%24SECRET%2Fredis@localhost:6379/0",
		"redis://:%24ENV%2FREDIS_PASSWORD@localhost:6379/0",
	} {
		if _, err := redisOptions(u, ""); err == nil || !strings.Contains(err.Error(), "redis_password") {
			t.Errorf("%s: the URL's unresolved password must not be sent to Redis (err %v)", u, err)
		}
	}
	for _, ref := range []string{"$SECRET/redis", "$ENV/REDIS_PASSWORD", "refused-credential-reference", "$ENC/abc"} {
		if _, err := redisOptions("redis://localhost:6379", ref); err == nil {
			t.Errorf("%s: an unresolved reference must not be sent to Redis", ref)
		} else if strings.Contains(err.Error(), "redis://") {
			t.Errorf("%s: error repeats the URL: %v", ref, err)
		}
	}
}

func TestRedisOptionsErrorOmitsURL(t *testing.T) {
	_, err := redisOptions("redis://:hunter2@local host:6379", "")
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("error contains the URL's password: %v", err)
	}
}

func TestNewRedisStore_RefusedCredentialNeverConnects(t *testing.T) {
	// No Redis listens here; the refusal comes before any connection.
	_, err := NewRedisStore(context.Background(), "redis://127.0.0.1:1", "refused-credential-reference")
	if err == nil || !strings.Contains(err.Error(), "redis_password") {
		t.Errorf("err = %v, want a redis_password error", err)
	}
	_, err = NewRedisStore(context.Background(), "redis://127.0.0.1:1", "")
	if err == nil || !strings.Contains(err.Error(), "redis connection failed") {
		t.Errorf("err = %v, want a connection error", err)
	}
}

func TestRedisStore_Password(t *testing.T) {
	requireRedis(t)
	ctx := context.Background()
	rc, err := newRedisWithPassword(ctx, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close(ctx)
	if _, err := NewRedisStore(ctx, "redis://"+rc.Addr(), ""); err == nil {
		t.Error("connected without the password")
	}
	s, err := NewRedisStore(ctx, "redis://"+rc.Addr(), "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
}
