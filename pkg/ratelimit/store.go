package ratelimit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// Store holds the counters. Every operation is atomic on its own: the memory
// store locks the keys' stripes, the Redis store runs a Lua script, so
// gateways sharing a Redis count together.
//
// Counters are stored as JSON {"c":<count>,"u":<unix time>} on both
// backends, as the plugin stored them. A counter that does not decode is a
// storage error (ErrCorruptCounter), never read as zero.
type Store interface {
	// EvalSlidingWindow returns the sliding window count over the current and
	// previous buckets BEFORE adding incrDelta to the current bucket.
	EvalSlidingWindow(ctx context.Context, currentKey, previousKey string, windowSeconds int, nowUnix int64, incrDelta int, ttl time.Duration) (effectiveCount int, err error)
	// IncrementIfBelow increments a concurrent counter only if it is below
	// limit. It returns the count before the increment and whether it was
	// applied.
	IncrementIfBelow(ctx context.Context, key string, limit int, ttl time.Duration) (currentCount int, allowed bool, err error)
	// DecrementCounter decrements a concurrent counter, floored at 0.
	DecrementCounter(ctx context.Context, key string, ttl time.Duration) (newCount int, err error)
	// Close releases the backend's connections.
	Close() error
}

// ErrCorruptCounter marks a stored counter that does not decode.
var ErrCorruptCounter = errors.New("corrupt rate limit counter")

// ErrStoreClosed is returned by a memory store after Close.
var ErrStoreClosed = errors.New("rate limit store is closed")

// counterState is a stored counter.
type counterState struct {
	Count     int   `json:"c"`
	UpdatedAt int64 `json:"u"`
}

// slidingWindowCount blends the previous bucket, weighted by how much of it
// the window still covers, with the current one.
func slidingWindowCount(previousCount, currentCount int, nowUnix int64, windowSeconds int) int {
	w := int64(windowSeconds)
	elapsed := nowUnix - bucketEpoch(nowUnix, windowSeconds)
	if elapsed < 0 {
		elapsed = 0
	}
	if elapsed >= w {
		return currentCount
	}
	weightPrevious := float64(w-elapsed) / float64(w)
	return int(float64(previousCount)*weightPrevious) + currentCount
}

// bucketEpoch is the start of the bucket nowUnix falls in.
func bucketEpoch(nowUnix int64, windowSeconds int) int64 {
	return nowUnix - nowUnix%int64(windowSeconds)
}

// --- memory store ---

const memoryShards = 256

type memoryEntry struct {
	value   []byte
	expires time.Time
}

type memoryShard struct {
	mu      sync.Mutex
	entries map[string]memoryEntry
}

// MemoryStore keeps the counters in this process: limits are counted per
// gateway. Keys are spread over striped shards, each with its own lock, and
// expire after their TTL.
type MemoryStore struct {
	shards [memoryShards]memoryShard
	now    func() time.Time
	stop   chan struct{}
	once   sync.Once
	closed bool // read under every shard's lock; set holding all of them
}

// memorySweepInterval is how often expired counters are removed.
const memorySweepInterval = time.Minute

// NewMemoryStore returns an empty memory store. Close stops its sweeper.
func NewMemoryStore() *MemoryStore {
	s := &MemoryStore{now: time.Now, stop: make(chan struct{})}
	for i := range s.shards {
		s.shards[i].entries = make(map[string]memoryEntry)
	}
	go s.sweep()
	return s
}

// shard is the FNV-1a hash of key modulo the shard count, computed without
// allocating (it runs several times per counter operation).
func (s *MemoryStore) shard(key string) int {
	h := uint32(2166136261)
	for i := 0; i < len(key); i++ {
		h ^= uint32(key[i])
		h *= 16777619
	}
	return int(h % memoryShards)
}

// lock locks the shards of keys in index order, so two operations on the
// same pair of keys never deadlock, and returns the unlock.
func (s *MemoryStore) lock(keys ...string) (func(), error) {
	idx := make([]int, 0, len(keys))
	for _, k := range keys {
		i := s.shard(k)
		dup := false
		for _, j := range idx {
			dup = dup || i == j
		}
		if !dup {
			idx = append(idx, i)
		}
	}
	slices.Sort(idx)
	for _, i := range idx {
		s.shards[i].mu.Lock()
	}
	unlock := func() {
		for _, i := range idx {
			s.shards[i].mu.Unlock()
		}
	}
	if s.closed {
		unlock()
		return nil, ErrStoreClosed
	}
	return unlock, nil
}

// read decodes key's counter; a missing or expired key is zero. The key's
// shard must be locked.
func (s *MemoryStore) read(key string, now time.Time) (int, error) {
	e, ok := s.shards[s.shard(key)].entries[key]
	if !ok || !now.Before(e.expires) {
		return 0, nil
	}
	var st counterState
	if err := json.Unmarshal(e.value, &st); err != nil {
		return 0, fmt.Errorf("%w %q: %v", ErrCorruptCounter, key, err)
	}
	return st.Count, nil
}

// write stores key's counter. The key's shard must be locked.
func (s *MemoryStore) write(key string, count int, now time.Time, ttl time.Duration) {
	value, _ := json.Marshal(counterState{Count: count, UpdatedAt: now.Unix()})
	s.shards[s.shard(key)].entries[key] = memoryEntry{value: value, expires: now.Add(ttl)}
}

// EvalSlidingWindow implements Store.
func (s *MemoryStore) EvalSlidingWindow(_ context.Context, currentKey, previousKey string, windowSeconds int, nowUnix int64, incrDelta int, ttl time.Duration) (int, error) {
	unlock, err := s.lock(currentKey, previousKey)
	if err != nil {
		return 0, err
	}
	defer unlock()
	now := s.now()
	prev, err := s.read(previousKey, now)
	if err != nil {
		return 0, err
	}
	cur, err := s.read(currentKey, now)
	if err != nil {
		return 0, err
	}
	effective := slidingWindowCount(prev, cur, nowUnix, windowSeconds)
	if incrDelta != 0 {
		s.write(currentKey, cur+incrDelta, now, ttl)
	}
	return effective, nil
}

// IncrementIfBelow implements Store.
func (s *MemoryStore) IncrementIfBelow(_ context.Context, key string, limit int, ttl time.Duration) (int, bool, error) {
	unlock, err := s.lock(key)
	if err != nil {
		return 0, false, err
	}
	defer unlock()
	now := s.now()
	count, err := s.read(key, now)
	if err != nil {
		return 0, false, err
	}
	if count >= limit {
		return count, false, nil
	}
	s.write(key, count+1, now, ttl)
	return count, true, nil
}

// DecrementCounter implements Store.
func (s *MemoryStore) DecrementCounter(_ context.Context, key string, ttl time.Duration) (int, error) {
	unlock, err := s.lock(key)
	if err != nil {
		return 0, err
	}
	defer unlock()
	now := s.now()
	count, err := s.read(key, now)
	if err != nil {
		return 0, err
	}
	if count--; count < 0 {
		count = 0
	}
	s.write(key, count, now, ttl)
	return count, nil
}

// Close stops the sweeper and drops the counters. Later operations fail
// with ErrStoreClosed.
func (s *MemoryStore) Close() error {
	s.once.Do(func() {
		close(s.stop)
		for i := range s.shards {
			s.shards[i].mu.Lock()
		}
		s.closed = true
		for i := range s.shards {
			s.shards[i].entries = nil
			s.shards[i].mu.Unlock()
		}
	})
	return nil
}

func (s *MemoryStore) sweep() {
	t := time.NewTicker(memorySweepInterval)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			s.removeExpired(s.now())
		}
	}
}

func (s *MemoryStore) removeExpired(now time.Time) {
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		for k, e := range sh.entries {
			if !now.Before(e.expires) {
				delete(sh.entries, k)
			}
		}
		sh.mu.Unlock()
	}
}
