package services

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// manyValues is more values than either database takes in one statement
// (SQLite 32,766, Postgres 65,535).
const manyValues = 65600

// largeSnapshot has every list of a snapshot that is stored with multi-row
// INSERTs, each with more than manyValues values.
func largeSnapshot(at time.Time, checksum string) *pb.ConfigurationSnapshot {
	const targets, apps, entities, oauth = 8, 2750, 5500, 11000 // 3 values per grant, at least 12 per entity, 6 per OAuth row
	created := timestamppb.New(at.Add(-time.Hour))
	snap := snapshotAt(at, checksum, nil, nil)
	ids := make([]uint32, targets)
	for i := range ids {
		id := uint32(i + 1)
		ids[i] = id
		snap.Llms = append(snap.Llms, syncLLM(id, fmt.Sprintf("llm-%d", id), created.AsTime()))
		snap.Filters = append(snap.Filters, &pb.FilterConfig{Id: id, Name: fmt.Sprintf("filter-%d", id), IsActive: true, CreatedAt: created, UpdatedAt: created})
		snap.ModelRouters = append(snap.ModelRouters, &pb.ModelRouterConfig{Id: id, Name: fmt.Sprintf("router-%d", id), Slug: fmt.Sprintf("router-%d", id), IsActive: true, CreatedAt: created, UpdatedAt: created})
		snap.SemanticRouters = append(snap.SemanticRouters, &pb.SemanticRouterConfig{Id: id, Name: fmt.Sprintf("semantic-%d", id), Slug: fmt.Sprintf("semantic-%d", id), ConfigJson: "{}", IsActive: true, CreatedAt: created, UpdatedAt: created})
	}
	for id := uint32(1); id <= apps; id++ {
		app := syncApp(id, ids, created.AsTime())
		app.ToolIds, app.DatasourceIds, app.ModelRouterIds, app.SemanticRouterIds = ids, ids, ids, ids
		snap.Apps = append(snap.Apps, app)
	}
	for id := uint32(1); id <= entities; id++ {
		name := fmt.Sprintf("entity-%d", id)
		snap.Tools = append(snap.Tools, &pb.ToolConfig{Id: id, Name: name, Slug: name, IsActive: true, FilterIds: ids[:4], CreatedAt: created, UpdatedAt: created})
		snap.Datasources = append(snap.Datasources, &pb.DatasourceConfig{Id: id, Name: name, IsActive: true, CreatedAt: created, UpdatedAt: created})
	}
	for id := uint32(1); id <= oauth; id++ {
		name := fmt.Sprintf("oauth-%d", id)
		snap.OauthClients = append(snap.OauthClients, &pb.OAuthClientConfig{Id: id, ClientId: name, ClientName: name, CreatedAt: created, UpdatedAt: created})
		snap.AccessTokens = append(snap.AccessTokens, &pb.AccessTokenConfig{Id: id, TokenHash: name, ClientId: name, AppId: 1, CreatedAt: created, UpdatedAt: created,
			ExpiresAt: timestamppb.New(at.Add(time.Hour))})
	}
	return snap
}

// largeCounts are the rows of each list that is stored in batches, and the
// Apps.
func largeCounts(t *testing.T, db *gorm.DB) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for _, model := range []any{&database.App{}, &database.AppLLM{}, &database.AppTool{}, &database.AppDatasource{}, &database.AppModelRouter{},
		&database.AppSemanticRouter{}, &database.Tool{}, &database.ToolFilter{}, &database.Datasource{}, &database.OAuthClientEdge{}, &database.AccessTokenEdge{}} {
		var n int64
		require.NoError(t, db.Model(model).Count(&n).Error)
		counts[fmt.Sprintf("%T", model)] = n
	}
	return counts
}

// Lists longer than a database takes in one statement are stored, and the next
// push replaces them. A push that fails in a late batch changes nothing.
func TestEdgeSync_LargeSnapshot_Postgres(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		s := persistingSync(t, db, "")
		at := time.Now().Add(-time.Hour)
		large := largeSnapshot(at, "large")
		require.NoError(t, s.SyncConfiguration(large))
		full := map[string]int64{"*database.App": 2750, "*database.AppLLM": 22000, "*database.AppTool": 22000, "*database.AppDatasource": 22000,
			"*database.AppModelRouter": 22000, "*database.AppSemanticRouter": 22000, "*database.Tool": 5500, "*database.ToolFilter": 22000,
			"*database.Datasource": 5500, "*database.OAuthClientEdge": 11000, "*database.AccessTokenEdge": 11000}
		require.Equal(t, full, largeCounts(t, db))

		// All but one App go, and the last batch of the last list fails.
		next := largeSnapshot(at.Add(time.Minute), "next")
		next.Apps = next.Apps[:1]
		fail := true
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:fail_late", func(tx *gorm.DB) {
			if rows, ok := tx.Statement.Dest.([]database.AccessTokenEdge); ok && fail && rows[len(rows)-1].ID == 11000 {
				_ = tx.AddError(errors.New("no room left"))
			}
		}))
		require.ErrorContains(t, s.SyncConfiguration(next), "no room left")
		assert.Equal(t, full, largeCounts(t, db), "the configuration it had")
		assert.Equal(t, "large", storedRow(t, db).Checksum)

		fail = false
		require.NoError(t, s.SyncConfiguration(next))
		full["*database.App"] = 1
		for _, grants := range []string{"LLM", "Tool", "Datasource", "ModelRouter", "SemanticRouter"} {
			full["*database.App"+grants] = 8
		}
		assert.Equal(t, full, largeCounts(t, db))
	})
}

// Statements that take one value per App or per grant target work with more of
// them than a database takes in one statement.
func TestEdgeSync_ManyIDs_Postgres(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		cutoff := time.Now().Add(-time.Hour)
		apps := make([]database.App, 2*manyValues)
		keep := make([]uint, 0, manyValues)
		for i := range apps {
			apps[i] = database.App{Model: gorm.Model{ID: uint(i + 1), CreatedAt: cutoff.Add(time.Minute)}, Name: "a"}
			if i%2 == 0 {
				keep = append(keep, apps[i].ID)
			}
		}
		apps[1].Namespace = "other"
		require.NoError(t, db.Omit("LLMs", "Credentials").CreateInBatches(&apps, 1000).Error)
		require.NoError(t, db.Create(&[]database.LLM{{Model: gorm.Model{ID: 1}, Name: "l", Slug: "l", Vendor: "openai"}}).Error)
		last := keep[len(keep)-1]
		grants := []database.AppLLM{{AppID: 1, LLMID: 1, IsActive: true}, {AppID: last, LLMID: 1, IsActive: true}}
		require.NoError(t, db.Create(&grants).Error)
		for _, app := range []uint{1, last} {
			require.NoError(t, db.Create(&database.AppTool{AppID: app, ToolID: 1}).Error)
			require.NoError(t, db.Create(&database.AppDatasource{AppID: app, DatasourceID: 1}).Error)
			require.NoError(t, db.Create(&database.AppModelRouter{AppID: app, ModelRouterID: 1}).Error)
			require.NoError(t, db.Create(&database.AppSemanticRouter{AppID: app, SemanticRouterID: 1}).Error)
		}

		visible := func() (n int64) {
			require.NoError(t, db.Model(&database.App{}).Count(&n).Error)
			return n
		}
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return retireMissing(tx, &database.App{}, "", keep) }))
		require.EqualValues(t, len(keep)+1, visible(), "the App of another namespace stays, too")

		kept, err := NewEdgeSyncService(db, "").appsNewerThan(db, nil, cutoff)
		require.NoError(t, err)
		assert.Len(t, kept.appIDs, len(keep))
		// The grants of the first and of the last App, read in different batches.
		require.Len(t, kept.llms, 2)
		require.Len(t, kept.tools, 2)
		require.Len(t, kept.datasources, 2)
		require.Len(t, kept.modelRouters, 2)
		require.Len(t, kept.semanticRouters, 2)

		require.NoError(t, db.Where("1 = 1").Delete(&database.AppLLM{}).Error)
		for id := uint(2); id <= manyValues; id++ {
			kept.llms = append(kept.llms, database.AppLLM{AppID: 1, LLMID: id})
		}
		require.NoError(t, kept.restore(db))
		var restored int64
		require.NoError(t, db.Model(&database.AppLLM{}).Count(&restored).Error)
		assert.EqualValues(t, 2, restored, "those whose LLM exists")

		require.NoError(t, retireMissing(db, &database.App{}, "", nil))
		assert.EqualValues(t, 1, visible(), "none kept")
	})
}
