package llmclient

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	sr "github.com/TykTechnologies/midsommar/v2/pkg/semanticrouting"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/closingvendor"
)

// The cached clients are closed when their LLM is edited, when the cache is
// full and on Close; an unchanged LLM keeps its client.
func TestClients_ClosesReplacedClients(t *testing.T) {
	v := closingvendor.Register(t)
	c := New(nil)
	ctx := context.Background()
	ask := func(id uint, key string) {
		t.Helper()
		_, err := c.GenerateFor(ctx, &models.LLM{ID: id, Vendor: closingvendor.Name, APIKey: key}, "m", "s", "u", 1)
		require.NoError(t, err)
	}
	embed := func(id uint, key string) {
		t.Helper()
		_, err := c.Embed(ctx, sr.ModelRef{EmbedderID: id, Vendor: string(closingvendor.Name), Model: "m", APIKey: key}, []string{"a"})
		require.NoError(t, err)
	}
	for _, use := range []func(uint, string){ask, embed} {
		built, closed := v.Built(), v.Closed()
		use(1, "k")
		use(1, "k")
		assert.Equal(t, built+1, v.Built(), "unchanged: the same client")
		use(1, "rotated")
		assert.Equal(t, built+2, v.Built())
		assert.Equal(t, closed+1, v.Closed(), "the old client is closed")

		for id := uint(2); id <= maxCachedClients; id++ {
			use(id, "k")
		}
		assert.Equal(t, closed+1, v.Closed())
		use(maxCachedClients+1, "k")
		assert.Equal(t, closed+1+maxCachedClients, v.Closed(), "a full cache is emptied")
	}
	c.Close()
	assert.Equal(t, v.Built(), v.Closed())
	assert.Zero(t, v.Misused())
	built := v.Built()
	ask(1, "k")
	embed(1, "k")
	assert.Equal(t, built+2, v.Built(), "a late call still works")
	assert.Equal(t, v.Built(), v.Closed(), "and leaves no client behind")
	assert.Zero(t, v.Misused())
}

// Calls in flight finish on the client they started with while the LLM is
// edited again and again (run with -race).
func TestClients_EditsDuringCalls(t *testing.T) {
	v := closingvendor.Register(t)
	v.Call = func() { time.Sleep(200 * time.Microsecond) }
	c := New(nil)
	keys := []string{"a", "b", "c"}
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				llm := &models.LLM{ID: 1, Vendor: closingvendor.Name, APIKey: keys[(i/5+w)%len(keys)]}
				_, err := c.GenerateFor(context.Background(), llm, "m", "s", "u", 1)
				assert.NoError(t, err)
				_, err = c.Embed(context.Background(), sr.ModelRef{EmbedderID: 1, Vendor: string(closingvendor.Name), Model: "m", APIKey: llm.APIKey}, []string{"a"})
				assert.NoError(t, err)
			}
		}()
	}
	wg.Wait()
	c.Close()
	assert.Equal(t, v.Built(), v.Closed(), "every client is closed once")
	assert.Zero(t, v.Misused())
}
