package ratelimit

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// The storage can change at runtime: memory -> Redis -> memory takes effect
// at once, the same storage keeps the limiter and its counts, and a replaced
// store is closed (a Redis pool released).
func TestSwitch_ChangesStorageAtRuntime(t *testing.T) {
	url := redisURL(t)
	sw := NewSwitch()
	sw.closeAfter = 0
	t.Cleanup(func() { _ = sw.Close() })
	rules := []Rule{rule("rpm", LimitRequests, 1, DimGlobal)}
	check := func(l *Limiter) Decision { return l.Evaluate(context.Background(), rules, Request{}).Decision }

	memory := Storage{Backend: "memory", FailOpen: true}
	l := sw.Limiter(memory)
	if check(l) != Allow || check(sw.Limiter(memory)) != Refuse {
		t.Fatal("the same storage must keep the limiter and its counts")
	}
	memStore := l.store

	l = sw.Limiter(Storage{Backend: "redis", RedisURL: url, FailOpen: false})
	redisStore, ok := l.store.(*RedisStore)
	if !ok {
		t.Fatalf("store %T, want Redis", l.store)
	}
	if check(l) != Allow {
		t.Error("a new store starts empty")
	}
	waitClosed(t, func() error {
		_, _, err := memStore.IncrementIfBelow(context.Background(), "probe", 1, time.Minute)
		return err
	}, ErrStoreClosed.Error())

	l = sw.Limiter(memory)
	if _, ok := l.store.(*MemoryStore); !ok {
		t.Fatalf("store %T, want memory", l.store)
	}
	waitClosed(t, func() error {
		_, _, err := redisStore.IncrementIfBelow(context.Background(), "probe", 1, time.Minute)
		return err
	}, "client is closed")
}

func waitClosed(t *testing.T, op func() error, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := op(); err != nil && strings.Contains(err.Error(), want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the replaced store was not closed (want %q)", want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A Redis that cannot be used falls back to memory; requests are served.
func TestSwitch_UnusableRedisFallsBackToMemory(t *testing.T) {
	sw := NewSwitch()
	t.Cleanup(func() { _ = sw.Close() })
	for _, s := range []Storage{
		{Backend: "redis", RedisURL: "redis://127.0.0.1:1/0"},
		{Backend: "redis", RedisURL: "redis://127.0.0.1:1/0", RedisPassword: "refused-credential-reference"},
	} {
		l := sw.Limiter(s)
		if _, ok := l.store.(*MemoryStore); !ok {
			t.Errorf("%+v: store %T, want the memory fallback", s, l.store)
		}
	}
}

func TestSwitch_Close(t *testing.T) {
	sw := NewSwitch()
	if err := sw.Close(); err != nil {
		t.Errorf("closing an unused switch: %v", err)
	}
	l := sw.Limiter(Storage{Backend: "memory"})
	if err := sw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.store.IncrementIfBelow(context.Background(), "k", 1, time.Minute); !errors.Is(err, ErrStoreClosed) {
		t.Errorf("after Close: %v", err)
	}
}
