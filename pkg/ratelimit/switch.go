package ratelimit

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// Storage names the counter store: memory, or a Redis server. FailOpen
// decides what a storage error does (see New).
type Storage struct {
	Backend       string // "memory" or "redis"
	RedisURL      string
	RedisPassword string
	FailOpen      bool
}

// Switch keeps one limiter for the storage a gateway is configured with. A
// change of fail_open alone gives a new limiter on the same store. A change
// of backend, URL or password rebuilds the store at runtime: the new store
// starts empty, and the old one is closed once requests checked against it
// can no longer need it.
type Switch struct {
	// closeAfter is how long a replaced store stays open: requests checked
	// against it still give their concurrent slots back and add their
	// tokens there. Past concurrentTTL its slots expire anyway.
	closeAfter time.Duration

	mu      sync.Mutex
	storage Storage
	store   Store
	lim     *Limiter
}

// NewSwitch returns a switch with no store yet; the first Limiter call
// builds it.
func NewSwitch() *Switch {
	return &Switch{closeAfter: concurrentTTL}
}

// Limiter returns the limiter for storage, building its store when storage
// differs from the one the current limiter was built for. A Redis that
// cannot be used (unreachable, a password that did not resolve) falls back
// to memory and logs why, as the Rate Limiter plugin did: limits are then
// counted per gateway until the storage changes again.
func (s *Switch) Limiter(storage Storage) *Limiter {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lim != nil && s.storage == storage {
		return s.lim
	}
	sameStore := s.store != nil && s.storage.Backend == storage.Backend &&
		s.storage.RedisURL == storage.RedisURL && s.storage.RedisPassword == storage.RedisPassword
	s.storage = storage
	if sameStore {
		s.lim = New(s.store, storage.FailOpen)
		return s.lim
	}
	old := s.store
	s.store = openStore(storage)
	s.lim = New(s.store, storage.FailOpen)
	if old != nil {
		log.Info().Str("backend", storage.Backend).Msg("rate limit: storage settings changed; counting in the new store")
		time.AfterFunc(s.closeAfter, func() {
			if err := old.Close(); err != nil {
				log.Warn().Err(err).Msg("rate limit: closing the replaced counter store")
			}
		})
	}
	return s.lim
}

func openStore(storage Storage) Store {
	if storage.Backend == "redis" {
		store, err := NewRedisStore(context.Background(), storage.RedisURL, storage.RedisPassword)
		if err == nil {
			log.Info().Msg("rate limit: counting in Redis")
			return store
		}
		log.Error().Err(err).Msg("rate limit: Redis set-up failed, counting in memory (limits are counted per gateway, not shared)")
	}
	return NewMemoryStore()
}

// Close closes the current store (the Redis pool) at shutdown.
func (s *Switch) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.store == nil {
		return nil
	}
	err := s.store.Close()
	s.store, s.lim = nil, nil
	return err
}
