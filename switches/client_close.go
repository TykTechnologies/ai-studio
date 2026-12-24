package switches

import (
	"io"
	"log/slog"
	"sync"
)

// CloseClient releases what a vendor client holds (an llms.Model from
// FetchDriver or an embedder from GetEmbedder), if its driver has anything to
// release: the Vertex clients keep gRPC connections open until they are
// closed. Whoever builds a client closes it, after its last call has returned.
func CloseClient(client any) {
	c, ok := client.(io.Closer)
	if !ok {
		return
	}
	if err := c.Close(); err != nil {
		slog.Warn("closing a vendor client failed", "error", err)
	}
}

// SharedClient is a vendor client used by several calls at once. It is closed
// when it is retired and the last call using it has ended.
type SharedClient[T any] struct {
	client T

	mu      sync.Mutex
	users   int
	retired bool
}

// NewSharedClient wraps client, which the SharedClient then owns.
func NewSharedClient[T any](client T) *SharedClient[T] {
	return &SharedClient[T]{client: client}
}

// Acquire returns the client for one call and the function that ends the use;
// ok is false when the client has been retired.
func (s *SharedClient[T]) Acquire() (client T, release func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired {
		var none T
		return none, func() {}, false
	}
	s.users++
	return s.client, sync.OnceFunc(s.release), true
}

func (s *SharedClient[T]) release() {
	s.mu.Lock()
	s.users--
	last := s.retired && s.users == 0
	s.mu.Unlock()
	if last {
		CloseClient(s.client)
	}
}

// Retire lets nobody else use the client and closes it, now or when the last
// call using it ends.
func (s *SharedClient[T]) Retire() {
	s.mu.Lock()
	idle := !s.retired && s.users == 0
	s.retired = true
	s.mu.Unlock()
	if idle {
		CloseClient(s.client)
	}
}

// Retired reports whether Retire was called.
func (s *SharedClient[T]) Retired() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.retired
}
