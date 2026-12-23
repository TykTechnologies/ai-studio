package services

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/studiodb"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// waitForTokenAuthReaders returns once n goroutines wait in
// EndpointsWithTokenAuth for the read in progress. A test's read calls it, so
// that the read cannot end before every request it is meant to serve has
// arrived, however late the scheduler starts them.
func waitForTokenAuthReaders(t *testing.T, n int) {
	buf := make([]byte, 1<<20)
	waiting := 0
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		size := runtime.Stack(buf, true)
		if size == len(buf) {
			buf = make([]byte, 2*len(buf))
			continue
		}
		waiting = 0
		for _, g := range strings.Split(string(buf[:size]), "\n\n") {
			if strings.Contains(g, "sync.(*Mutex).Lock") && strings.Contains(g, ".EndpointsWithTokenAuth(") {
				waiting++
			}
		}
		if waiting >= n {
			return
		}
	}
	t.Errorf("%d of %d requests wait for the read", waiting, n)
}

// The embedded gateway's endpoints with token auth: a request cancelled
// while it reads still gets, and leaves, the set for the others; concurrent
// requests that find the copy stale read the database once between them.
// (Visor on #1272; .55)
func TestEndpointsWithTokenAuth_SharedRead(t *testing.T) {
	db := studiodb.Open(t)
	require.NoError(t, models.SaveEndpointTokenAuth(db, &models.EndpointTokenAuth{ObjectType: models.EndpointTypeLLM, ObjectID: 7, Enabled: true}))
	require.NoError(t, models.SaveEndpointTokenAuth(db, &models.EndpointTokenAuth{ObjectType: models.EndpointTypeTool, ObjectID: 8}))
	svc := NewService(db)

	var reads, waiters int
	var mu sync.Mutex
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:endpoint_token_auth_reads", func(tx *gorm.DB) {
		if tx.Statement.Table == "endpoint_token_auths" {
			mu.Lock()
			reads++
			n := waiters
			waiters = 0 // only the first read waits
			mu.Unlock()
			waitForTokenAuthReaders(t, n)
		}
	}))

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	set, err := svc.EndpointsWithTokenAuth(cancelled)
	require.NoError(t, err, "the read is not cancelled with the request")
	assert.Equal(t, map[string]bool{models.EndpointKey(models.EndpointTypeLLM, 7): true}, set)

	// Stale: the copy is past its TTL.
	svc.tokenAuthEndpoints.cur.Store(&embeddedTokenAuthSet{at: time.Now().Add(-time.Hour), set: map[string]bool{}})
	mu.Lock()
	reads, waiters = 0, 19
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

// Two Services (two embedded Studios in one process) on different
// databases keep their own copies: each sees its own endpoints, and
// neither drops the other's copy. (Visor on #1272)
func TestEndpointsWithTokenAuth_PerService(t *testing.T) {
	open := func(llmID uint) (*Service, *int) {
		db := studiodb.Open(t)
		require.NoError(t, models.SaveEndpointTokenAuth(db, &models.EndpointTokenAuth{ObjectType: models.EndpointTypeLLM, ObjectID: llmID, Enabled: true}))
		reads := new(int)
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:endpoint_token_auth_reads", func(tx *gorm.DB) {
			if tx.Statement.Table == "endpoint_token_auths" {
				*reads++
			}
		}))
		return NewService(db), reads
	}
	a, readsA := open(1)
	b, readsB := open(2)

	for i := 0; i < 3; i++ {
		setA, err := a.EndpointsWithTokenAuth(context.Background())
		require.NoError(t, err)
		assert.Equal(t, map[string]bool{models.EndpointKey(models.EndpointTypeLLM, 1): true}, setA)
		setB, err := b.EndpointsWithTokenAuth(context.Background())
		require.NoError(t, err)
		assert.Equal(t, map[string]bool{models.EndpointKey(models.EndpointTypeLLM, 2): true}, setB)
	}
	assert.Equal(t, 1, *readsA, "a's copy is not dropped by b's reads")
	assert.Equal(t, 1, *readsB)
}

// A Service with no database fails closed instead of dereferencing nil.
// (Visor on #1272)
func TestEndpointsWithTokenAuth_NoDatabase(t *testing.T) {
	_, err := (&Service{}).EndpointsWithTokenAuth(context.Background())
	assert.Error(t, err)
	var nilService *Service
	_, err = nilService.EndpointsWithTokenAuth(context.Background())
	assert.Error(t, err)
}

// A failed read is shared by the requests that waited for it: they fail
// closed together instead of each reading again in turn (a lock convoy);
// a later request reads again. (Visor on #1272)
func TestEndpointsWithTokenAuth_FailedReadShared(t *testing.T) {
	db := studiodb.Open(t)
	svc := NewService(db)

	var mu sync.Mutex
	reads, failing := 0, true
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:endpoint_token_auth_fails", func(tx *gorm.DB) {
		if tx.Statement.Table != "endpoint_token_auths" {
			return
		}
		mu.Lock()
		reads++
		first, fail := reads == 1, failing
		mu.Unlock()
		if first {
			waitForTokenAuthReaders(t, 19)
		}
		if fail {
			_ = tx.AddError(errors.New("database is unavailable"))
		}
	}))

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := svc.EndpointsWithTokenAuth(context.Background())
			assert.Error(t, err, "fails closed")
		}()
	}
	close(start)
	wg.Wait()
	mu.Lock()
	assert.Equal(t, 1, reads, "one read for the requests that queued behind it")
	failing = false
	mu.Unlock()

	_, err := svc.EndpointsWithTokenAuth(context.Background())
	require.NoError(t, err, "a later request reads again")
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 2, reads)
}
