package data_session

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/closingvendor"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/embeddings"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/schema"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/vectorstores"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/vectorstores/pgvector"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/vectorstores/redisvector"
)

// The stores that hold connections must have a Close that closeStore finds.
var (
	_ io.Closer = pgvector.Store{}
	_ io.Closer = &redisvector.Store{}
)

// countedStore counts its closes, and the calls that end on a closed store.
type countedStore struct {
	err            error
	closed, misuse atomic.Int64
}

func (s *countedStore) use() error {
	if s.closed.Load() > 0 {
		s.misuse.Add(1)
	}
	return s.err
}

func (s *countedStore) AddDocuments(context.Context, []schema.Document, ...vectorstores.Option) ([]string, error) {
	return nil, s.use()
}

func (s *countedStore) SimilaritySearch(context.Context, string, int, ...vectorstores.Option) ([]schema.Document, error) {
	return nil, s.use()
}

func (s *countedStore) Close() error { s.closed.Add(1); return nil }

// countedPool replaces the PostgreSQL pool of openPostgres with one whose
// connections are counted. A statement fails with err, or returns no rows.
type countedPool struct {
	pingErr, err   error
	pools          atomic.Int64
	opened, closed atomic.Int64
}

func countPools(t *testing.T, p *countedPool) *countedPool {
	saved := openPool
	openPool = func(pgx.ConnConfig) *sql.DB { p.pools.Add(1); return sql.OpenDB(p) }
	t.Cleanup(func() { openPool = saved })
	return p
}

func (p *countedPool) Connect(context.Context) (driver.Conn, error) {
	if p.pingErr != nil {
		return nil, p.pingErr
	}
	p.opened.Add(1)
	return &countedConn{p}, nil
}
func (p *countedPool) Driver() driver.Driver { return nil }

type countedConn struct{ p *countedPool }

func (c *countedConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not used") }
func (c *countedConn) Close() error                        { c.p.closed.Add(1); return nil }
func (c *countedConn) Begin() (driver.Tx, error)           { return c, nil }
func (c *countedConn) Commit() error                       { return nil }
func (c *countedConn) Rollback() error                     { return nil }
func (c *countedConn) CheckNamedValue(*driver.NamedValue) error {
	return nil
}
func (c *countedConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(1), c.p.err
}
func (c *countedConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	if c.p.err != nil {
		return nil, c.p.err
	}
	return noRows{}, nil
}

type noRows struct{}

func (noRows) Columns() []string         { return []string{"id"} }
func (noRows) Close() error              { return nil }
func (noRows) Next([]driver.Value) error { return io.EOF }

func countedSource(t *testing.T, storeType, conn string) *DataSession {
	closingvendor.Register(t)
	return NewDataSession(map[uint]*models.Datasource{1: {
		Name: "d", DBSourceType: storeType, DBConnString: conn, DBName: "c", AllowInternalHost: true,
		Embedder: &models.Embedder{Vendor: closingvendor.Name, ModelName: "m"},
	}})
}

// Every call that opens a vector store closes it once, after its last use,
// and so it does with the database connections it opens itself.
func TestStoresAreClosed(t *testing.T) {
	const viaStore, viaPool = 1, 1
	filter := map[string]string{"k": "v"}
	calls := map[string]struct {
		stores, pools int64
		call          func(*DataSession) error
	}{
		"Search":         {viaStore, 0, func(ds *DataSession) error { _, err := ds.Search("q", 1); return err }},
		"StoreEmbedding": {viaStore, 0, func(ds *DataSession) error { return ds.StoreEmbedding(1, []schema.Document{{PageContent: "a"}}) }},
		"SearchByVector": {viaStore, viaPool, func(ds *DataSession) error { _, err := ds.SearchByVector(1, []float32{1}, 1); return err }},
		"StoreDocumentsWithVectors": {viaStore, viaPool, func(ds *DataSession) error {
			return ds.StoreDocumentsWithVectors(1, []string{"a"}, [][]float32{{1}}, []map[string]any{{}})
		}},
		"DeleteDocumentsByMetadata": {0, viaPool, func(ds *DataSession) error {
			_, err := ds.DeleteDocumentsByMetadata(1, filter, "AND", false)
			return err
		}},
		"QueryByMetadataOnly": {0, viaPool, func(ds *DataSession) error {
			_, _, err := ds.QueryByMetadataOnly(1, filter, "AND", 1, 0)
			return err
		}},
		"ListNamespaces":  {0, viaPool, func(ds *DataSession) error { _, err := ds.ListNamespaces(1); return err }},
		"DeleteNamespace": {0, viaPool, func(ds *DataSession) error { return ds.DeleteNamespace(1, "c") }},
	}
	for name, c := range calls {
		for _, failure := range []error{nil, errors.New("the database failed")} {
			t.Run(name+map[bool]string{true: "/works", false: "/fails"}[failure == nil], func(t *testing.T) {
				var opened atomic.Int64
				store := &countedStore{err: failure}
				saved := openStore
				openStore = func(*DataSession, *models.Datasource, *embeddings.EmbedderImpl) (vectorstores.VectorStore, error) {
					opened.Add(1)
					return store, nil
				}
				t.Cleanup(func() { openStore = saved })
				pool := countPools(t, &countedPool{err: failure})

				err := c.call(countedSource(t, VECTOR_PGVECTOR, "postgres://u:p@db.example/v"))
				if failure != nil {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
				assert.Equal(t, c.stores, opened.Load(), "stores opened")
				assert.Equal(t, c.stores, store.closed.Load(), "stores closed")
				assert.Zero(t, store.misuse.Load())
				assert.Equal(t, c.pools, pool.pools.Load(), "pools opened")
				assert.Equal(t, c.pools > 0, pool.opened.Load() > 0, "connections opened")
				assert.Equal(t, pool.opened.Load(), pool.closed.Load(), "connections closed")
			})
		}
	}
}

// A pool whose first connection fails is closed too: gorm.Open returns no
// database then.
func TestOpenPostgresClosesAFailedPool(t *testing.T) {
	var pool *sql.DB
	saved := openPool
	openPool = func(pgx.ConnConfig) *sql.DB {
		pool = sql.OpenDB(&countedPool{pingErr: errors.New("refused")})
		return pool
	}
	t.Cleanup(func() { openPool = saved })
	_, _, err := openPostgres(&models.Datasource{DBConnString: "postgres://u:p@db.example/v"})
	require.ErrorContains(t, err, "refused")
	assert.ErrorContains(t, pool.Ping(), "database is closed")
}

// A store that does not close does not hold up the answer.
func TestCloseStoreIsBounded(t *testing.T) {
	release := make(chan struct{})
	ended := make(chan struct{})
	start := time.Now()
	closeStore(closerFunc(func() error { <-release; close(ended); return nil }))
	assert.Less(t, time.Since(start), closeWait+2*time.Second)
	close(release)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the close did not go on in the background")
	}
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

// openConns counts the open connections of a listener.
type openConns struct {
	net.Listener
	accepted, open atomic.Int64
}

func (l *openConns) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.accepted.Add(1)
	l.open.Add(1)
	return &openConn{Conn: c, l: l}, nil
}

type openConn struct {
	net.Conn
	l      *openConns
	closed atomic.Bool
}

func (c *openConn) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		c.l.open.Add(-1)
	}
	return c.Conn.Close()
}

func listen(t *testing.T) *openConns {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	return &openConns{Listener: ln}
}

func (l *openConns) assertAllClosed(t *testing.T) {
	t.Helper()
	assert.Positive(t, l.accepted.Load())
	assert.Eventually(t, func() bool { return l.open.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "connections stayed open")
}

// The calls with a ready vector open Pinecone's index connection themselves.
func TestPineconeIndexConnectionsAreClosed(t *testing.T) {
	ln := listen(t)
	srv := grpc.NewServer(grpc.UnknownServiceHandler(func(any, grpc.ServerStream) error {
		return status.Error(codes.InvalidArgument, "refused by the test")
	}))
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)

	ds := countedSource(t, VECTOR_PINECONE, "http://"+ln.Addr().String())
	ds.Sources[1].DBConnAPIKey = "k"
	_, err := ds.SearchByVector(1, []float32{1}, 1)
	require.ErrorContains(t, err, "refused by the test")
	err = ds.StoreDocumentsWithVectors(1, []string{"a"}, [][]float32{{1}}, nil)
	require.ErrorContains(t, err, "refused by the test")
	ln.assertAllClosed(t)
}

// realSource is a datasource with an embedder that returns vectors.
func realSource(t *testing.T, storeType, conn, name string) *DataSession {
	d := qdrantSource(1, fakeVectorBackend(t).URL, name)
	d.DBSourceType, d.DBConnString, d.AllowInternalHost = storeType, conn, true
	return NewDataSession(map[uint]*models.Datasource{1: d})
}

// connectionsAfter runs 100 searches and returns how many connections are
// open afterwards, without a garbage collection in between.
func connectionsAfter(t *testing.T, ds *DataSession, open func() int) int {
	before := open()
	start := time.Now()
	for range 100 {
		docs, err := ds.Search("q", 1)
		require.NoError(t, err)
		require.Len(t, docs, 1)
	}
	left := open() - before
	t.Logf("%d connections open after 100 searches, %s for each search", left, time.Since(start)/100)
	return left
}

// PGVECTOR_TEST_DSN: see TestPGVectorAddDocuments.
func TestPGVectorConnectionsAreClosed(t *testing.T) {
	dsn := os.Getenv("PGVECTOR_TEST_DSN")
	if dsn == "" {
		t.Skip("PGVECTOR_TEST_DSN not set")
	}
	admin, err := pgx.Connect(context.Background(), dsn)
	require.NoError(t, err)
	defer admin.Close(context.Background())
	ds := realSource(t, VECTOR_PGVECTOR, dsn, "kq8t_docs")
	require.NoError(t, ds.StoreEmbedding(1, []schema.Document{{PageContent: "a"}}))

	open := func() (n int) {
		// The server notices a closed connection a moment later.
		time.Sleep(200 * time.Millisecond)
		require.NoError(t, admin.QueryRow(context.Background(),
			"SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend'").Scan(&n))
		return n
	}
	assert.LessOrEqual(t, connectionsAfter(t, ds, open), 0)

	before := open()
	for range 20 {
		_, _ = ds.SearchByVector(1, []float32{1}, 1) // the table has other columns; the call fails
		_, err := ds.ListNamespaces(1)
		require.NoError(t, err)
	}
	assert.LessOrEqual(t, open()-before, 0)

	// A user who may not set up the store gets none, and leaves no connection.
	for _, sql := range []string{"DROP DATABASE IF EXISTS kq8t_empty", "DROP ROLE IF EXISTS kq8t_reader",
		"CREATE ROLE kq8t_reader LOGIN PASSWORD 'pw'", "CREATE DATABASE kq8t_empty"} {
		_, err := admin.Exec(context.Background(), sql)
		require.NoError(t, err)
	}
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	u.User, u.Path = url.UserPassword("kq8t_reader", "pw"), "/kq8t_empty"
	ds.Sources[1].DBConnString = u.String()
	before = open()
	for range 20 {
		_, err := ds.Search("q", 1)
		require.ErrorContains(t, err, "permission denied")
	}
	assert.LessOrEqual(t, open()-before, 0)
}

// REDIS_TEST_URL is a Redis with the search module, e.g.
// docker run -p 6380:6379 redis:8-alpine and redis://127.0.0.1:6380.
func TestRedisConnectionsAreClosed(t *testing.T) {
	redisURL := os.Getenv("REDIS_TEST_URL")
	if redisURL == "" {
		t.Skip("REDIS_TEST_URL not set")
	}
	ctx := context.Background()
	opt, err := redis.ParseURL(redisURL)
	require.NoError(t, err)
	opt.Protocol = 2
	admin := redis.NewClient(opt)
	defer admin.Close()
	ds := realSource(t, VECTOR_REDIS, redisURL, "kq8t")

	open := func() int {
		time.Sleep(200 * time.Millisecond)
		list, err := admin.ClientList(ctx).Result()
		require.NoError(t, err)
		return strings.Count(strings.TrimSpace(list), "\n") + 1
	}

	// Without the index there is no store, and still no connection stays open.
	admin.Do(ctx, "FT.DROPINDEX", "kq8t")
	before := open()
	for range 20 {
		_, err := ds.Search("q", 1)
		require.ErrorIs(t, err, redisvector.ErrNotExistedIndex)
	}
	assert.LessOrEqual(t, open()-before, 0)

	require.NoError(t, admin.Do(ctx, "FT.CREATE", "kq8t", "ON", "HASH", "PREFIX", "1", "doc:kq8t", "SCHEMA",
		"content", "TEXT", "content_vector", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", 3, "DISTANCE_METRIC", "COSINE").Err())
	require.NoError(t, ds.StoreEmbedding(1, []schema.Document{{PageContent: "a", Metadata: map[string]any{}}}))
	assert.LessOrEqual(t, connectionsAfter(t, ds, open), 0)
}
