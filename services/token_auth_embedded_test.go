package services

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/studiodb"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The embedded gateway's endpoints with token auth: a request cancelled
// while it reads still gets, and leaves, the set for the others; concurrent
// requests that find the copy stale read the database once between them.
// (Visor on #1272; .55)
func TestEndpointsWithTokenAuth_SharedRead(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, studiodb.Migrate(db))
	require.NoError(t, models.SaveEndpointTokenAuth(db, &models.EndpointTokenAuth{ObjectType: models.EndpointTypeLLM, ObjectID: 7, Enabled: true}))
	require.NoError(t, models.SaveEndpointTokenAuth(db, &models.EndpointTokenAuth{ObjectType: models.EndpointTypeTool, ObjectID: 8}))
	svc := NewService(db)

	var reads int
	var mu sync.Mutex
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:endpoint_token_auth_reads", func(tx *gorm.DB) {
		if tx.Statement.Table == "endpoint_token_auths" {
			mu.Lock()
			reads++
			mu.Unlock()
			time.Sleep(50 * time.Millisecond) // the others arrive while it reads
		}
	}))

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	set, err := svc.EndpointsWithTokenAuth(cancelled)
	require.NoError(t, err, "the read is not cancelled with the request")
	assert.Equal(t, map[string]bool{models.EndpointKey(models.EndpointTypeLLM, 7): true}, set)

	// Stale: the copy is past its TTL.
	embeddedTokenAuth.cur.Store(&embeddedTokenAuthSet{db: db, at: time.Now().Add(-time.Hour), set: map[string]bool{}})
	mu.Lock()
	reads = 0
	mu.Unlock()
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got, err := svc.EndpointsWithTokenAuth(context.Background())
			assert.NoError(t, err)
			assert.True(t, got[models.EndpointKey(models.EndpointTypeLLM, 7)])
		}()
	}
	close(start)
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, reads, "one read for all the requests that found it stale")
}
