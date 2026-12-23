package switches

import (
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

type countingCloser struct{ closed int }

func (c *countingCloser) Close() error { c.closed++; return nil }

func TestCloseClient(t *testing.T) {
	c := &countingCloser{}
	CloseClient(c)
	assert.Equal(t, 1, c.closed)
	CloseClient(struct{}{}) // most drivers have nothing to close
	CloseClient(nil)
}

// A shared client is closed once, after it was retired and its last call has
// ended, and nobody gets a retired one.
func TestSharedClient(t *testing.T) {
	c := &countingCloser{}
	s := NewSharedClient(c)
	got, release1, ok := s.Acquire()
	require.True(t, ok)
	assert.Same(t, c, got)
	_, release2, ok := s.Acquire()
	require.True(t, ok)

	s.Retire()
	s.Retire()
	assert.True(t, s.Retired())
	_, _, ok = s.Acquire()
	assert.False(t, ok, "a retired client is not handed out")
	release1()
	release1() // a second release of the same use counts for nothing
	assert.Zero(t, c.closed, "a call still uses it")
	release2()
	assert.Equal(t, 1, c.closed)

	idle := &countingCloser{}
	NewSharedClient(idle).Retire()
	assert.Equal(t, 1, idle.closed, "an unused client closes at once")
}

// A closed client of any vendor leaves no goroutines behind. The Google
// clients open gRPC connections as soon as they are built.
func TestClosedClientsLeaveNoGoroutines(t *testing.T) {
	const clients = 30
	for vendor, endpoint := range map[models.Vendor]string{
		models.OPENAI:   "http://127.0.0.1:1",
		models.GOOGLEAI: "",
		models.VERTEX:   "proj:us-central1",
	} {
		for kind, build := range map[string]func() (any, error){
			"chat": func() (any, error) {
				return FetchDriver(&models.LLM{Name: "L", Vendor: vendor, APIKey: "ya29.test", APIEndpoint: endpoint},
					&models.LLMSettings{ModelName: "m"}, nil, nil)
			},
			"embedder": func() (any, error) {
				return GetEmbedder(&models.EmbedderSpec{Vendor: vendor, APIKey: "ya29.test", Endpoint: endpoint, Model: "m"})
			},
		} {
			t.Run(string(vendor)+"/"+kind, func(t *testing.T) {
				run := func(n int) {
					for i := 0; i < n; i++ {
						c, err := build()
						require.NoError(t, err)
						CloseClient(c)
					}
				}
				run(1) // what a vendor's package starts once
				before := runtime.NumGoroutine()
				run(clients)
				assert.Eventually(t, func() bool { return runtime.NumGoroutine() < before+clients/2 }, 10*time.Second, 20*time.Millisecond,
					"goroutines stay behind")
			})
		}
	}
}
