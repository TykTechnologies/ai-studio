package models_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func migrateIntegrity(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.AutoMigrate(&models.ToolDefinitionPin{}, &models.IntegrityAlert{}, &models.IntegrityAlertSession{}, &models.IntegrityAlertLimit{}, &models.IntegrityToolWatch{}))
}

// toolCall is a call of a session that had version v of the tool search.
func toolCall(session string, v byte, at time.Time, flags ...string) *models.LedgerCallRows {
	namespace := models.DefaultNamespace
	return &models.LedgerCallRows{
		Call: &models.LedgerCall{CalledAt: at, AppID: 1, UserID: 2, SessionID: session, WireFormat: contextledger.FormatAnthropic, KeyID: 1,
			EdgeNamespace: &namespace},
		AgentType: "claude_code", SpanID: []byte(session + "-------")[:8],
		Tools: []models.ToolSighting{{Server: "docs", Tool: "search", HashVersion: 1, Hash: hash(v), Flags: flags}},
	}
}

type integrity struct {
	t  *testing.T
	db *gorm.DB
}

func (i integrity) see(now time.Time, calls ...*models.LedgerCallRows) (opened int64) {
	i.t.Helper()
	var all models.IntegrityOpened
	require.NoError(i.t, i.db.Transaction(func(tx *gorm.DB) (err error) {
		all, err = models.StoreToolDefinitions(tx, calls, now)
		return err
	}))
	return int64(len(all.Alerts))
}

func (i integrity) pin(v byte) (p models.ToolDefinitionPin) {
	i.t.Helper()
	require.NoError(i.t, i.db.Where("definition_hash = ?", hash(v)).Order("id").First(&p).Error)
	return p
}

func (i integrity) approve(v byte, at time.Time) uint {
	i.t.Helper()
	id := i.pin(v).ID
	require.NoError(i.t, i.db.Model(&models.ToolDefinitionPin{}).Where("id = ?", id).
		Updates(map[string]any{"status": models.IntegrityApproved, "approved_at": at}).Error)
	return id
}

func (i integrity) alerts() (out []models.IntegrityAlert) {
	i.t.Helper()
	require.NoError(i.t, i.db.Order("id").Find(&out).Error)
	return out
}

func (i integrity) sessions(alert uint) (out []string) {
	i.t.Helper()
	require.NoError(i.t, i.db.Model(&models.IntegrityAlertSession{}).Where("alert_id = ?", alert).Order("session_id").Pluck("session_id", &out).Error)
	return out
}

func TestStoreToolDefinitions_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateIntegrity(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)

		// First sight waits for approval, and so does a change until then.
		assert.Zero(t, i.see(now, toolCall("a", 1, now.Add(-time.Minute)), toolCall("b", 1, now.Add(time.Hour)), toolCall("b", 2, now)))
		first := i.pin(1)
		assert.Equal(t, models.IntegrityPending, first.Status)
		assert.Equal(t, []any{"claude_code", contextledger.FormatAnthropic, "docs", "search", int16(1), int32(1)},
			[]any{first.AgentType, first.WireFormat, first.Server, first.Tool, first.HashVersion, first.KeyID})
		assert.True(t, first.FirstSeenAt.Equal(now.Add(-time.Minute)), first.FirstSeenAt)
		assert.True(t, first.LastSeenAt.Equal(now), "not in the future: %s", first.LastSeenAt)
		assert.Equal(t, []byte("b-------"), first.LastSpanID)
		assert.Empty(t, i.alerts())

		// A version that differs from the approved one has one alert, and the
		// approved one has none.
		approved := i.approve(1, now)
		assert.EqualValues(t, 1, i.see(now, toolCall("c", 1, now), toolCall("c", 3, now), toolCall("d", 3, now), toolCall("d", 3, now)))
		alerts := i.alerts()
		require.Len(t, alerts, 1)
		assert.Equal(t, models.IntegrityToolDefinition, alerts[0].Kind)
		assert.Equal(t, i.pin(3).ID, alerts[0].VersionID)
		assert.Equal(t, &approved, alerts[0].PreviousVersionID)
		assert.Equal(t, models.IntegrityAlertOpen, alerts[0].Status)
		assert.Equal(t, []string{"c", "d"}, i.sessions(alerts[0].ID))
		var c models.IntegrityAlertSession
		require.NoError(t, db.Where("session_id = ?", "c").First(&c).Error)
		assert.Equal(t, []any{uint(1), uint(2), "claude_code", []byte("c-------")}, []any{c.AppID, c.UserID, c.AgentType, c.SpanID})

		// Seen again: more sessions, no more alerts.
		later := now.Add(2 * time.Hour)
		assert.Zero(t, i.see(later, toolCall("d", 3, later), toolCall("e", 3, later)))
		alerts = i.alerts()
		require.Len(t, alerts, 1)
		assert.Equal(t, []string{"c", "d", "e"}, i.sessions(alerts[0].ID))
		assert.True(t, alerts[0].LastSeenAt.Equal(later))
		assert.True(t, i.pin(3).LastSeenAt.Equal(later))

		// A version known from before the approval has its alert once it is seen
		// again; the latest approval is the one it differs from.
		approved = i.approve(3, later)
		assert.EqualValues(t, 1, i.see(later, toolCall("f", 2, later), toolCall("f", 3, later)))
		alerts = i.alerts()
		require.Len(t, alerts, 2)
		assert.Equal(t, i.pin(2).ID, alerts[1].VersionID)
		assert.Equal(t, &approved, alerts[1].PreviousVersionID)
		assert.Equal(t, []string{"c", "d", "e"}, i.sessions(alerts[0].ID), "an approved version")

		// Its approval stays when it is seen again.
		again := later.Add(2 * time.Hour)
		assert.Zero(t, i.see(again, toolCall("i", 3, again)))
		assert.Equal(t, models.IntegrityApproved, i.pin(3).Status)
		assert.True(t, i.pin(3).LastSeenAt.Equal(again))
		assert.Equal(t, []byte("i-------"), i.pin(3).LastSpanID)

		// The same tool of another agent, format, server, key or rules is another.
		for n, change := range []func(*models.LedgerCallRows){
			func(c *models.LedgerCallRows) { c.AgentType = "codex" },
			func(c *models.LedgerCallRows) { c.Call.WireFormat = contextledger.FormatOpenAI },
			func(c *models.LedgerCallRows) { c.Tools[0].Server = "" },
			func(c *models.LedgerCallRows) { c.Tools[0].Tool = "find" },
			func(c *models.LedgerCallRows) { c.Call.KeyID = 2 },
			func(c *models.LedgerCallRows) { c.Tools[0].HashVersion = 2 },
		} {
			c := toolCall("g", 4, later)
			change(c)
			assert.Zero(t, i.see(later, c), n)
		}

		// Hidden text needs no approved version to be worth a look.
		assert.EqualValues(t, 1, i.see(later, toolCall("h", 5, later, contextledger.FlagTags), func() *models.LedgerCallRows {
			c := toolCall("h", 6, later, contextledger.FlagBidi)
			c.Tools[0].Tool = "find"
			i.see(later, c)
			return c
		}()))
		alerts = i.alerts()
		require.Len(t, alerts, 4)
		assert.Equal(t, []string{contextledger.FlagBidi}, alerts[2].Flags)
		assert.Nil(t, alerts[2].PreviousVersionID)
		assert.Equal(t, []string{contextledger.FlagTags}, alerts[3].Flags)
		assert.Equal(t, &approved, alerts[3].PreviousVersionID)
	})
}

// Replicas that store the same new versions at once, in batches of another
// order, neither fail nor store or alert twice.
func TestStoreToolDefinitions_Replicas_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	migrateIntegrity(t, db)
	i := integrity{t, db}
	now := time.Now().UTC().Truncate(time.Microsecond)
	const tools, replicas = 700, 6
	batch := func(session string, v byte, reverse bool) *models.LedgerCallRows {
		c := toolCall(session, v, now)
		c.Tools = nil
		for n := range tools {
			if reverse {
				n = tools - 1 - n
			}
			c.Tools = append(c.Tools, models.ToolSighting{Server: "docs", Tool: fmt.Sprint("tool", n), HashVersion: 1, Hash: hash(v)})
		}
		return c
	}
	i.see(now, batch("a", 1, false))
	require.NoError(t, db.Model(&models.ToolDefinitionPin{}).Where("1 = 1").Updates(map[string]any{"status": models.IntegrityApproved, "approved_at": now}).Error)

	var wg sync.WaitGroup
	opened, errs := make([]models.IntegrityOpened, replicas), make([]error, replicas)
	for r := range replicas {
		wg.Go(func() {
			errs[r] = db.Transaction(func(tx *gorm.DB) (err error) {
				opened[r], err = models.StoreToolDefinitions(tx, []*models.LedgerCallRows{batch(fmt.Sprint("s", r), 2, r%2 == 0)}, now)
				return err
			})
		})
	}
	wg.Wait()
	var total int64
	for r := range replicas {
		require.NoError(t, errs[r])
		total += int64(len(opened[r].Alerts))
	}
	assert.EqualValues(t, tools, total)
	var pins, alerts, sessions int64
	require.NoError(t, db.Model(&models.ToolDefinitionPin{}).Count(&pins).Error)
	require.NoError(t, db.Model(&models.IntegrityAlert{}).Count(&alerts).Error)
	require.NoError(t, db.Model(&models.IntegrityAlertSession{}).Count(&sessions).Error)
	assert.Equal(t, []int64{2 * tools, tools, replicas * tools}, []int64{pins, alerts, sessions})
}

// Erasing a session takes it out of the alerts, by the id the client declared
// and by its calls, and off the tool definitions. The alerts stay.
func TestPurgeAgentTraceSession_Integrity_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		i.see(now, toolCall("a", 1, now))
		i.approve(1, now)
		otherApp := toolCall("a", 2, now.Add(-time.Minute))
		otherApp.Call.AppID = 9
		i.see(now, otherApp, toolCall("a", 2, now), toolCall("b", 2, now), toolCall("c", 2, now), toolCall("c", 3, now))
		alerts := i.alerts()
		require.Len(t, alerts, 2)
		require.Equal(t, []byte("c-------"), i.pin(2).LastSpanID)

		session := func(id, external string, span string) {
			require.NoError(t, db.Create(&models.AgentTraceSession{ID: id, AppID: 1, ExternalID: external, Source: "declared", Status: "closed",
				StartedAt: now, LastActivityAt: now, ContentMode: "metadata", RetentionUntil: now.Add(time.Hour)}).Error)
			require.NoError(t, db.Create(&models.AgentTraceSpan{AppID: 1, SpanID: []byte(span), TraceID: []byte("0123456789abcdef"), SessionID: id,
				Kind: "llm.inference", Status: "ok", StartTime: now}).Error)
		}
		session("s1", "a", "another-") // the call of the alert is past the traces' retention
		session("s2", "", "c-------")  // no declared id
		for _, id := range []string{"s1", "s2"} {
			_, err := models.PurgeAgentTraceSession(db, 1, id)
			require.NoError(t, err)
		}
		assert.Equal(t, alerts, i.alerts())
		assert.Equal(t, []string{"a", "b"}, i.sessions(alerts[0].ID), "a is another App's")
		assert.Empty(t, i.sessions(alerts[1].ID))
		for _, v := range []byte{2, 3} {
			assert.Empty(t, i.pin(v).LastSpanID)
			assert.Zero(t, i.pin(v).LastAppID)
		}
		assert.Equal(t, []byte("a-------"), i.pin(1).LastSpanID, "not a call of the traces")

		// Only the content of a call is erased. Its alerts still name it, so that
		// erasing the session later finds them.
		_, err := models.PurgeAgentTraceContent(db, 1, [][]byte{[]byte("a-------"), []byte("b-------")})
		require.NoError(t, err)
		assert.Empty(t, i.pin(1).LastSpanID)
		var spans [][]byte
		require.NoError(t, db.Model(&models.IntegrityAlertSession{}).Order("app_id").Pluck("span_id", &spans).Error)
		require.Len(t, spans, 2)
		assert.Equal(t, [][]byte{[]byte("b-------"), []byte("a-------")}, spans)
		session("s3", "", "b-------")
		_, err = models.PurgeAgentTraceSession(db, 1, "s3")
		require.NoError(t, err)
		assert.Equal(t, []string{"a"}, i.sessions(alerts[0].ID), "of another App")
	})
}

// Each namespace has its own versions, approvals and alerts, also of the same
// tool in one batch. What one sees or approves says nothing to another.
func TestStoreToolDefinitions_Namespaces_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateIntegrity(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		in := func(namespace string, app uint, session string, v byte, flags ...string) *models.LedgerCallRows {
			c := toolCall(session, v, now, flags...)
			c.Call.EdgeNamespace, c.Call.AppID = &namespace, app
			return c
		}
		pin := func(namespace string, v byte) (p models.ToolDefinitionPin) {
			t.Helper()
			require.NoError(t, db.Where("namespace = ? AND definition_hash = ?", namespace, hash(v)).Take(&p).Error)
			return p
		}

		assert.Zero(t, i.see(now, in("a", 1, "a1", 1), in("b", 2, "b1", 1)))
		a, b := pin("a", 1), pin("b", 1)
		assert.NotEqual(t, a.ID, b.ID)
		assert.Equal(t, []any{uint(1), []byte("a1------"), uint(2), []byte("b1------")}, []any{a.LastAppID, a.LastSpanID, b.LastAppID, b.LastSpanID})

		// Approved in a, it still waits in b, and a change is one only in a.
		require.NoError(t, db.Model(&a).Updates(map[string]any{"status": models.IntegrityApproved, "approved_at": now}).Error)
		assert.EqualValues(t, 1, i.see(now, in("a", 1, "a2", 2), in("b", 2, "b2", 2), in("b", 2, "b2", 1)))
		assert.Equal(t, models.IntegrityPending, pin("b", 1).Status)
		alerts := i.alerts()
		require.Len(t, alerts, 1)
		assert.Equal(t, pin("a", 2).ID, alerts[0].VersionID)
		assert.Equal(t, &a.ID, alerts[0].PreviousVersionID)
		assert.Equal(t, []string{"a2"}, i.sessions(alerts[0].ID))

		// A version approved in b does not hide it in a, and the other way round.
		b2 := pin("b", 2)
		require.NoError(t, db.Model(&b2).Updates(map[string]any{"status": models.IntegrityApproved, "approved_at": now}).Error)
		assert.EqualValues(t, 1, i.see(now, in("a", 1, "a3", 2), in("b", 2, "b3", 1), in("b", 2, "b3", 2)))
		alerts = i.alerts()
		require.Len(t, alerts, 2)
		assert.Equal(t, []string{"a2", "a3"}, i.sessions(alerts[0].ID))
		assert.Equal(t, b.ID, alerts[1].VersionID)
		assert.Equal(t, &b2.ID, alerts[1].PreviousVersionID)
		assert.Equal(t, []string{"b3"}, i.sessions(alerts[1].ID))

		// Hidden text has an alert in each.
		assert.EqualValues(t, 2, i.see(now, in("a", 1, "a4", 3, contextledger.FlagTags), in("b", 2, "b4", 3, contextledger.FlagTags)))

		unknown := in("", 1, "c", 9, contextledger.FlagTags)
		unknown.Call.EdgeNamespace = nil
		assert.Zero(t, i.see(now, unknown), "no namespace is known")
		var pins int64
		require.NoError(t, db.Model(&models.ToolDefinitionPin{}).Count(&pins).Error)
		assert.EqualValues(t, 6, pins)
	})
}

// A database of schema 101 gets the namespace in both unique indexes and keeps
// its rows, also when the migration stopped halfway. Older code that starts on
// it again leaves the indexes as they are.
func TestIntegrityVersionsGetNamespaces_Postgres(t *testing.T) {
	type tool struct {
		ID             uint   `gorm:"primaryKey"`
		AgentType      string `gorm:"size:64;not null;uniqueIndex:idx_tool_definition_pins_version,priority:1"`
		WireFormat     string `gorm:"size:32;not null;uniqueIndex:idx_tool_definition_pins_version,priority:2"`
		Server         string `gorm:"size:255;not null;uniqueIndex:idx_tool_definition_pins_version,priority:3"`
		Tool           string `gorm:"size:255;not null;uniqueIndex:idx_tool_definition_pins_version,priority:4"`
		HashVersion    int16  `gorm:"not null;default:1;uniqueIndex:idx_tool_definition_pins_version,priority:5"`
		KeyID          int32  `gorm:"not null;default:0;uniqueIndex:idx_tool_definition_pins_version,priority:6"`
		DefinitionHash []byte `gorm:"not null;uniqueIndex:idx_tool_definition_pins_version,priority:7"`
		models.IntegrityVersion
	}
	type file struct {
		ID          uint   `gorm:"primaryKey"`
		Name        string `gorm:"size:255;not null;uniqueIndex:idx_instruction_file_versions_version,priority:1"`
		HashVersion int16  `gorm:"not null;default:1;uniqueIndex:idx_instruction_file_versions_version,priority:2"`
		KeyID       int32  `gorm:"not null;default:0;uniqueIndex:idx_instruction_file_versions_version,priority:3"`
		ContentHash []byte `gorm:"not null;uniqueIndex:idx_instruction_file_versions_version,priority:4"`
		models.IntegrityVersion
	}
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		now := time.Now().UTC().Truncate(time.Microsecond)
		seen := models.IntegrityVersion{FirstSeenAt: now, LastSeenAt: now}
		indexes := map[string]string{"tool_definition_pins": "idx_tool_definition_pins_version", "instruction_file_versions": "idx_instruction_file_versions_version"}
		older := func() {
			t.Helper()
			require.NoError(t, db.Table("tool_definition_pins").AutoMigrate(&tool{}))
			require.NoError(t, db.Table("instruction_file_versions").AutoMigrate(&file{}))
		}
		require.NoError(t, db.Migrator().DropTable(&models.ToolDefinitionPin{}, &models.InstructionFileVersion{}))
		older()
		require.NoError(t, db.Table("tool_definition_pins").Create(&tool{AgentType: "codex", WireFormat: "openai", Server: "s", Tool: "t", DefinitionHash: hash(1), IntegrityVersion: seen}).Error)
		require.NoError(t, db.Table("instruction_file_versions").Create(&file{Name: "CLAUDE.md", ContentHash: hash(1), IntegrityVersion: seen}).Error)

		check := func(namespace string) {
			t.Helper()
			for _, c := range []struct {
				model any
				row   func(namespace string) any
			}{
				{&models.ToolDefinitionPin{}, func(ns string) any {
					return &models.ToolDefinitionPin{Namespace: ns, AgentType: "codex", WireFormat: "openai", Server: "s", Tool: "t", DefinitionHash: hash(1), IntegrityVersion: seen}
				}},
				{&models.InstructionFileVersion{}, func(ns string) any {
					return &models.InstructionFileVersion{Namespace: ns, Name: "CLAUDE.md", ContentHash: hash(1), IntegrityVersion: seen}
				}},
			} {
				var kept int64
				require.NoError(t, db.Model(c.model).Where("id = 1 AND namespace = ?", models.DefaultNamespace).Count(&kept).Error)
				assert.EqualValues(t, 1, kept, "the row from before")
				assert.Error(t, db.Create(c.row(models.DefaultNamespace)).Error, "once per namespace")
				assert.NoError(t, db.Create(c.row(namespace)).Error, "and in another")
			}
		}
		if e == pgtest.Postgres { // another Studio in the same database, upgraded before
			var other string
			require.NoError(t, db.Raw("SELECT current_schema() || '_other'").Scan(&other).Error)
			require.NoError(t, db.Exec("CREATE SCHEMA "+other).Error)
			t.Cleanup(func() { assert.NoError(t, db.Exec("DROP SCHEMA "+other+" CASCADE").Error) })
			for table, index := range indexes {
				require.NoError(t, db.Exec("CREATE TABLE "+other+"."+table+" (id bigint, namespace text)").Error)
				require.NoError(t, db.Exec("CREATE UNIQUE INDEX "+index+" ON "+other+"."+table+" (namespace, id)").Error)
			}
		}
		// The analytics' migration alone replaces the indexes of both tables.
		require.NoError(t, models.MigrateAnalytics(db))
		assert.True(t, db.Migrator().HasIndex(&models.ToolDefinitionPin{}, "idx_tool_definition_pins_version"))
		assert.True(t, db.Migrator().HasIndex(&models.InstructionFileVersion{}, "idx_instruction_file_versions_version"))
		assert.Error(t, db.Table("instruction_file_versions").Create(&file{Name: "CLAUDE.md", ContentHash: hash(1), IntegrityVersion: seen}).Error, "there already")
		inOther := models.InstructionFileVersion{Namespace: "x", Name: "CLAUDE.md", ContentHash: hash(1), IntegrityVersion: seen}
		require.NoError(t, db.Create(&inOther).Error)
		require.NoError(t, db.Delete(&inOther).Error)
		i := integrity{t, db}
		other := toolCall("s", 1, now)
		namespace := "x"
		other.Call.EdgeNamespace = &namespace
		i.see(now, toolCall("s", 1, now), other)
		require.NoError(t, db.Exec("DELETE FROM tool_definition_pins WHERE id > 1").Error)

		require.NoError(t, models.InitModels(db))
		check("a")
		older()
		check("b")
		require.NoError(t, models.InitModels(db))
		check("c")

		// Stopped after the column, before the index. Older code that starts then
		// makes its own index.
		for _, namespace := range []string{"d", "e"} {
			for table, index := range indexes {
				require.NoError(t, db.Exec("DROP INDEX "+index).Error)
				require.NoError(t, db.Exec("DELETE FROM "+table+" WHERE id > 1").Error)
			}
			if namespace == "e" {
				older()
			}
			require.NoError(t, models.InitModels(db))
			check(namespace)
			assert.Zero(t, integrity{t, db}.see(now, toolCall("s", namespace[0], now)))
		}
	})
}

// The migration of one schema leaves the indexes of the next one in the search
// path alone, also when its own are not there.
func TestIntegrityVersionsGetNamespaces_OtherSchema_Postgres(t *testing.T) {
	setup := pgtest.OpenPostgres(t, 2)
	var name string
	require.NoError(t, setup.Raw("SELECT current_schema()").Scan(&name).Error)
	first, later := name+"_First", name+"_later" // one that needs quotes
	indexes := map[string]string{"tool_definition_pins": "idx_tool_definition_pins_version", "instruction_file_versions": "idx_instruction_file_versions_version"}
	for _, schema := range []string{first, later} {
		require.NoError(t, setup.Exec(`CREATE SCHEMA "`+schema+`"`).Error)
		t.Cleanup(func() { assert.NoError(t, setup.Exec(`DROP SCHEMA "`+schema+`" CASCADE`).Error) })
	}
	for table, index := range indexes { // as in schema 101, without the namespace
		require.NoError(t, setup.Exec(`CREATE TABLE "`+later+`".`+table+` (id bigint, key_id bigint)`).Error)
		require.NoError(t, setup.Exec(`CREATE UNIQUE INDEX `+index+` ON "`+later+`".`+table+` (key_id)`).Error)
	}

	cfg, err := pgx.ParseConfig(pgtest.URL(t, setup))
	require.NoError(t, err)
	cfg.RuntimeParams["search_path"] = `"` + first + `", "` + later + `"`
	pool := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { pool.Close() })
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{})
	require.NoError(t, err)

	namespaced := func(schema, index string) (is bool) {
		t.Helper()
		var def string
		require.NoError(t, setup.Raw("SELECT indexdef FROM pg_indexes WHERE schemaname = ? AND indexname = ?", schema, index).Scan(&def).Error)
		require.NotEmpty(t, def, "%s of %s is gone", index, schema)
		return strings.Contains(def, "(namespace, ")
	}
	check := func() {
		t.Helper()
		for _, index := range indexes {
			assert.True(t, namespaced(first, index), index)
			assert.False(t, namespaced(later, index), index)
		}
	}
	require.NoError(t, models.InitModels(db)) // a new schema
	check()

	// The older index in the current schema is replaced, and only that.
	for table, index := range indexes {
		require.NoError(t, db.Exec(`DROP INDEX "`+first+`".`+index).Error)
		require.NoError(t, db.Exec(`CREATE UNIQUE INDEX `+index+` ON "`+first+`".`+table+` (key_id)`).Error)
	}
	require.NoError(t, models.InitModels(db))
	check()
}

func TestPruneToolDefinitionPins_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateIntegrity(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		old := now.AddDate(0, 0, -100)
		other := toolCall("a", 4, old)
		other.Tools[0].Tool = "find"
		i.see(now, toolCall("a", 1, old), other)
		i.approve(1, old)
		i.see(now, toolCall("a", 2, old), toolCall("a", 3, now)) // both have alerts
		n, err := models.PruneToolDefinitionPins(db, now)
		require.NoError(t, err)
		assert.EqualValues(t, 1, n)
		var left []string
		require.NoError(t, db.Model(&models.ToolDefinitionPin{}).Distinct().Pluck("tool", &left).Error)
		assert.Equal(t, []string{"search"}, left)
	})
}

// A version that is approved while a batch with it is stored has no alert, however
// late that is.
func TestStoreToolDefinitions_ApprovedMeanwhile(t *testing.T) {
	// The versions are loaded with the first query of them. Approvals are with the
	// second one, and the last one reads whether they are approved by now.
	const all = 3
	for before := 2; before <= all; before++ {
		db := pgtest.OpenSQLite(t)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		i.see(now, toolCall("a", 1, now), toolCall("a", 2, now))
		i.approve(1, now)
		id, queries := i.pin(2).ID, 0
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register("approve", func(tx *gorm.DB) {
			if tx.Statement.Table != "tool_definition_pins" {
				return
			}
			if queries++; queries == before {
				assert.NoError(t, tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE tool_definition_pins SET status = 'approved', approved_at = ? WHERE id = ?", now, id).Error)
			}
		}))
		assert.Zero(t, i.see(now, toolCall("b", 2, now)))
		require.NoError(t, db.Callback().Query().Remove("approve"))
		assert.Equal(t, all, queries)
		assert.Equal(t, models.IntegrityApproved, i.pin(2).Status)
		assert.Empty(t, i.alerts())
	}
}

// Erasing a session finds its place in alerts whichever way the ids and spans
// are: inferred with the span expired or erased, declared by another id than the
// ledger has, and without a trace of the call.
func TestPurgeAgentTraceSession_IntegrityWithoutSpans_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		session := func(app uint, id, external string) {
			require.NoError(t, db.Create(&models.AgentTraceSession{ID: id, AppID: app, ExternalID: external, Source: "declared", Status: "closed",
				StartedAt: now, LastActivityAt: now, ContentMode: "metadata", RetentionUntil: now.Add(time.Hour)}).Error)
		}
		span := func(app uint, id, span string, at time.Time) {
			require.NoError(t, db.Create(&models.AgentTraceSpan{AppID: app, SpanID: []byte(span), TraceID: []byte("0123456789abcdef"), SessionID: id,
				Kind: "llm.inference", Status: "ok", StartTime: at}).Error)
		}
		call := func(name, trace string) *models.LedgerCallRows {
			c := toolCall(name, 1, now, contextledger.FlagTags)
			c.TraceSession = trace
			return c
		}
		off, old := call("off", ""), call("old", "")
		off.SpanID, old.SpanID = nil, nil
		other := call("expired", "")
		other.Call.AppID = 9
		i.see(now, call("expired", ""), call("erased", ""), call("child", "root"), off, old, call("stays", ""), other)

		// The span started before the cutoff, and its call was answered after it.
		session(1, "s-expired", "")
		span(1, "s-expired", "expired-", now.Add(-time.Minute))
		_, err := models.DeleteAgentTraceRowsBefore(db, models.AgentTraceRetentionSpans, now.Add(-time.Second), nil, 100)
		require.NoError(t, err)
		// An erasure takes one person's calls out of a session of several.
		session(1, "s-erased", "")
		span(1, "s-erased", "erased--", now)
		_, err = models.PurgeAgentTraceContent(db, 1, [][]byte{[]byte("erased--")})
		require.NoError(t, err)
		require.NoError(t, db.Where("app_id = 1").Delete(&models.AgentTraceSpan{}).Error)

		session(1, "s-root", "root")
		session(1, "s-off", "off")
		session(1, "s-old", "old")
		alert := i.alerts()[0].ID
		left := []string{"child", "erased", "expired", "expired", "off", "old", "stays"}
		for _, name := range []string{"expired", "erased", "child", "off", "old"} {
			id := "s-" + name
			if name == "child" {
				id = "s-root"
			}
			_, err := models.PurgeAgentTraceSession(db, 1, id)
			require.NoError(t, err)
			at := slices.Index(left, name)
			left = slices.Delete(left, at, at+1)
			assert.Equal(t, left, i.sessions(alert), name)
		}
		assert.Equal(t, []string{"expired", "stays"}, i.sessions(alert), "of another App, and another session")
		assert.Len(t, i.alerts(), 1)
	})
}

// Erasing a person needs no trace of their calls, stays in the Apps of who asks
// for it, and never matches the calls that name nobody.
func TestPurgeIntegritySessionsOfEndUser_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateIntegrity(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		long := strings.Repeat("jane", 100)
		var calls []*models.LedgerCallRows
		for _, c := range []struct {
			session             string
			app                 uint
			endUser, onBehalfOf string
		}{
			{"declared", 1, "jane", ""}, {"subject", 1, "", "jane"}, {"app-2", 2, "jane", "bob"}, {"long", 1, models.BoundTraceIdentity(long), ""},
			{"bob", 1, "bob", "bob"}, {"nobody", 1, "", ""},
		} {
			call := toolCall(c.session, 1, now, contextledger.FlagTags)
			call.SpanID, call.Call.AppID = nil, c.app
			call.IntegrityCaller = models.IntegrityCaller{EndUser: c.endUser, OnBehalfOf: c.onBehalfOf}
			calls = append(calls, call)
		}
		i.see(now, calls...)
		alert := i.alerts()[0].ID
		for _, c := range []struct {
			scope   models.AgentTraceAppScope
			endUser string
			deleted int64
			left    []string
		}{
			{models.AgentTraceAppScope{AllApps: true}, "", 0, []string{"app-2", "bob", "declared", "long", "nobody", "subject"}},
			{models.AgentTraceAppScope{AllApps: true}, "\x00", 0, []string{"app-2", "bob", "declared", "long", "nobody", "subject"}},
			{models.AgentTraceAppScope{}, "jane", 0, []string{"app-2", "bob", "declared", "long", "nobody", "subject"}},
			{models.AgentTraceAppScope{AppIDs: []uint{1}}, "jane", 2, []string{"app-2", "bob", "long", "nobody"}},
			{models.AgentTraceAppScope{AllApps: true}, "jane", 1, []string{"bob", "long", "nobody"}},
			{models.AgentTraceAppScope{AllApps: true}, long, 1, []string{"bob", "nobody"}},
		} {
			n, err := models.PurgeIntegritySessionsOfEndUser(db, c.scope, c.endUser)
			require.NoError(t, err)
			assert.Equal(t, c.deleted, n)
			assert.Equal(t, c.left, i.sessions(alert), "%q %+v", c.endUser, c.scope)
		}
		assert.Len(t, i.alerts(), 1)

		var row models.IntegrityAlertSession
		require.NoError(t, db.Where("session_id = ?", "bob").First(&row).Error)
		require.Equal(t, "bob", row.EndUser)
		body, err := json.Marshal(row)
		require.NoError(t, err)
		assert.NotContains(t, string(body), "end_user")
		assert.NotContains(t, string(body), "on_behalf_of")
	})
}

// No session outlives the metadata retention, also of an open alert and without
// a trace, with the spans' retention or on its own. The alert and the version
// stay, and the version names no call that is gone.
func TestPruneIntegritySessions_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		cutoff := now.Add(-30 * 24 * time.Hour)
		see := func() {
			i.see(now, toolCall("old", 1, cutoff.Add(-time.Second), contextledger.FlagTags), toolCall("new", 2, cutoff.Add(time.Second), contextledger.FlagTags))
		}
		all := func() (out []string) {
			require.NoError(t, db.Model(&models.IntegrityAlertSession{}).Order("session_id").Pluck("session_id", &out).Error)
			return out
		}
		see()
		require.Equal(t, []string{"new", "old"}, all())
		n, err := models.PruneIntegritySessions(db, cutoff)
		require.NoError(t, err)
		assert.EqualValues(t, 1, n)
		assert.Equal(t, []string{"new"}, all())
		assert.Len(t, i.alerts(), 2)
		assert.Empty(t, i.pin(1).LastSpanID)
		assert.Zero(t, i.pin(1).LastAppID)
		assert.NotEmpty(t, i.pin(2).LastSpanID)

		see()
		require.Equal(t, []string{"new", "old"}, all())
		app := uint(9)
		_, err = models.DeleteAgentTraceRowsBefore(db, models.AgentTraceRetentionSpans, cutoff, &app, 100)
		require.NoError(t, err)
		require.Equal(t, []string{"new", "old"}, all(), "of another App")
		_, err = models.DeleteAgentTraceRowsBefore(db, models.AgentTraceRetentionSpans, cutoff, nil, 100)
		require.NoError(t, err)
		assert.Equal(t, []string{"new"}, all())
	})
}

// An erasure in a transaction locks what a batch stored at the same time does, in
// the same order: both succeed.
func TestPurgeAgentTraceContent_WhileABatchIsStored_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	i := integrity{t, db}
	now := time.Now().UTC().Truncate(time.Microsecond)
	i.see(now, toolCall("a", 1, now.Add(-2*time.Hour), contextledger.FlagTags))
	require.NoError(t, db.Create(&models.AgentTraceSpan{AppID: 1, SpanID: []byte("a-------"), TraceID: []byte("0123456789abcdef"), SessionID: "s",
		Kind: "llm.inference", Status: "ok", StartTime: now.Add(-2 * time.Hour)}).Error)

	stored := make(chan error, 1)
	var once sync.Once
	var updated []string
	require.NoError(t, db.Callback().Update().After("gorm:update").Register("store", func(tx *gorm.DB) {
		table := tx.Statement.Table
		if table != "tool_definition_pins" && table != "integrity_alert_sessions" {
			return
		}
		updated = append(updated, table)
		once.Do(func() {
			go func() {
				stored <- db.Transaction(func(tx *gorm.DB) error {
					_, err := models.StoreToolDefinitions(tx, []*models.LedgerCallRows{toolCall("a", 1, now, contextledger.FlagTags)}, now)
					return err
				})
			}()
			time.Sleep(time.Second) // the batch has its first lock, or waits for it
		})
	}))
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		_, err := models.PurgeAgentTraceContent(tx, 1, [][]byte{[]byte("a-------")})
		return err
	}))
	require.NoError(t, <-stored)
	assert.Equal(t, []string{"tool_definition_pins", "integrity_alert_sessions"}, updated)
	var row models.IntegrityAlertSession
	require.NoError(t, db.First(&row).Error)
	assert.Equal(t, "s", row.TraceSession)
}

// Rows of schema 102 get the column and indexes of 103, and stay as they are.
func TestIntegrityTables_From102_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.InitModels(db))
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		i.see(now, toolCall("a", 1, now, contextledger.FlagTags))
		i.files(now, fileCall("a", 1, now, contextledger.FlagTags))
		var before, after []models.IntegrityAlertSession
		require.NoError(t, db.Order("alert_id").Find(&before).Error)
		require.Len(t, before, 2)

		versionIndexes(t, db)
		indexes := map[any][]string{&models.ToolDefinitionPin{}: nil, &models.InstructionFileVersion{}: nil}
		for model := range indexes {
			table := "tool_definition_pins"
			if _, ok := model.(*models.InstructionFileVersion); ok {
				table = "instruction_file_versions"
			}
			for _, name := range []string{"status_seen", "call_seen", "call"} {
				index := "idx_" + table + "_" + name
				indexes[model] = append(indexes[model], index)
				require.NoError(t, db.Migrator().DropIndex(model, index))
			}
		}
		require.NoError(t, db.Exec("ALTER TABLE integrity_alert_sessions DROP COLUMN hiding_path").Error)
		require.NoError(t, db.Exec("ALTER TABLE ledger_settings DROP COLUMN require_approved_files").Error)
		require.NoError(t, db.Exec("ALTER TABLE instruction_file_versions DROP COLUMN confidence").Error)

		require.NoError(t, models.InitModels(db))
		versionIndexes(t, db)
		if db.Dialector.Name() == "postgres" { // a new connection: this one has plans from before the upgrade
			pool, err := db.DB()
			require.NoError(t, err)
			pool.SetMaxIdleConns(0)
			pool.SetMaxIdleConns(1)
		}
		require.NoError(t, db.Order("alert_id, app_id").Find(&after).Error)
		assert.Equal(t, before, after)
		var confidence []string
		require.NoError(t, db.Model(&models.InstructionFileVersion{}).Pluck("confidence", &confidence).Error)
		assert.Equal(t, []string{"high"}, confidence)
		for model, names := range indexes {
			for _, name := range names {
				assert.True(t, db.Migrator().HasIndex(model, name), name)
			}
		}
		assert.Zero(t, i.files(now, fileCall("a", 1, now, contextledger.FlagPath)))
		require.NoError(t, db.Order("alert_id, app_id").Find(&after).Error)
		assert.True(t, after[1].HidingPath)
	})
}

// versionIndexes makes the ConcurrentIndexes of the tables of versions.
func versionIndexes(t *testing.T, db *gorm.DB) {
	for _, index := range models.ConcurrentIndexes {
		if strings.HasPrefix(index.On, "ON tool_definition_pins ") || strings.HasPrefix(index.On, "ON instruction_file_versions ") {
			require.NoError(t, models.EnsureConcurrentIndex(t.Context(), db, index))
		}
	}
}

// The retention and an erasure use the indexes that are there for them, on
// tables with many versions.
func TestIntegrityTables_QueryPlans_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 1)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	versionIndexes(t, db)
	require.NoError(t, db.Exec(`INSERT INTO instruction_file_versions (name, content_hash, status, flags, first_seen_at, last_seen_at, last_app_id, last_span_id)
		SELECT 'f', sha256(n::text::bytea), CASE WHEN n % 5 = 0 THEN 'pending' ELSE 'approved' END, '[]', now(), now() - n * interval '5 minutes', n % 50,
			CASE WHEN n < 20000 THEN substr(sha256(n::text::bytea), 1, 8) END FROM generate_series(1, 60000) n`).Error)
	require.NoError(t, db.Exec(`INSERT INTO tool_definition_pins (agent_type, wire_format, server, tool, definition_hash, status, flags, first_seen_at, last_seen_at, last_app_id, last_span_id)
		SELECT 'a', 'w', 's', 't', content_hash, status, flags, first_seen_at, last_seen_at, last_app_id, last_span_id FROM instruction_file_versions`).Error)
	require.NoError(t, db.Exec("ANALYZE").Error)
	now := time.Now().UTC()
	var statements []string
	var most int64 // rows a query returned
	plans := map[string]string{}
	record := func(tx *gorm.DB) {
		sql := tx.Statement.SQL.String()
		if tx.Statement.Table != "instruction_file_versions" && tx.Statement.Table != "tool_definition_pins" || strings.HasPrefix(sql, "EXPLAIN") {
			return
		}
		if strings.HasPrefix(sql, "SELECT") {
			most = max(most, tx.RowsAffected)
		}
		var lines []string
		rows, err := tx.Statement.ConnPool.QueryContext(t.Context(), "EXPLAIN "+sql, tx.Statement.Vars...)
		require.NoError(t, err)
		for rows.Next() {
			var line string
			require.NoError(t, rows.Scan(&line))
			lines = append(lines, line)
		}
		require.NoError(t, rows.Close())
		statements = append(statements, sql)
		plans[sql] = strings.Join(lines, "\n")
	}
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("plan", record))
	require.NoError(t, db.Callback().Delete().After("gorm:delete").Register("plan", record))
	uses := func(index string) {
		t.Helper()
		for _, table := range []string{"tool_definition_pins", "instruction_file_versions"} {
			at := slices.IndexFunc(statements, func(sql string) bool { return strings.Contains(plans[sql], "idx_"+table+"_"+index+" ") })
			if assert.GreaterOrEqual(t, at, 0, "%s %s\n%v", table, index, plans) {
				t.Log(plans[statements[at]])
			}
		}
		clear(plans)
		statements = nil
	}
	_, err := models.PruneToolDefinitionPins(db, now)
	require.NoError(t, err)
	_, err = models.PruneInstructionFiles(db, now)
	require.NoError(t, err)
	uses("status_seen")
	_, err = models.PruneIntegritySessions(db, now.Add(-19000*5*time.Minute))
	require.NoError(t, err)
	uses("call_seen")
	var left, forgotten int64
	require.NoError(t, db.Model(&models.InstructionFileVersion{}).Where("last_span_id IS NOT NULL").Count(&left).Error)
	require.NoError(t, db.Model(&models.InstructionFileVersion{}).Where("last_span_id IS NULL AND last_app_id = 0").Count(&forgotten).Error)
	assert.InDelta(t, 19000, left, 1)
	assert.Greater(t, forgotten, int64(500), "several batches")
	clear(plans)
	statements = nil
	_, err = models.PurgeAgentTraceContent(db, 7, [][]byte{[]byte("one call"), []byte("another.")})
	require.NoError(t, err)
	uses("call")

	// A call can have any number of them. No query returns more than a batch,
	// unless the caller's transaction has to lock all of them in one order.
	for _, inTransaction := range []bool{false, true} {
		for _, table := range []string{"tool_definition_pins", "instruction_file_versions"} {
			require.NoError(t, db.Exec("UPDATE "+table+" SET last_app_id = 7, last_span_id = 'one call' WHERE id IN (SELECT id FROM "+table+" LIMIT 1200)").Error)
		}
		if inTransaction {
			assert.EqualValues(t, 500, most)
			err = db.Transaction(func(tx *gorm.DB) error {
				_, err := models.PurgeAgentTraceContent(tx, 7, [][]byte{[]byte("one call")})
				return err
			})
		} else {
			_, err = models.PurgeAgentTraceContent(db, 7, [][]byte{[]byte("one call")})
		}
		require.NoError(t, err)
		for _, model := range []any{&models.ToolDefinitionPin{}, &models.InstructionFileVersion{}} {
			require.NoError(t, db.Model(model).Where("last_span_id = ?", []byte("one call")).Count(&left).Error)
			assert.Zero(t, left)
		}
	}
}

// Alerts that get the same flag are updated together, whenever they were opened.
func TestIntegrityAlerts_OneUpdate_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.InitModels(db))
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		const files = 40
		var all []*models.LedgerCallRows
		for n := range files {
			c := fileCall("a", byte(n+1), now, contextledger.FlagTags)
			assert.EqualValues(t, 1, i.files(now.Add(time.Duration(n)*time.Second), c))
			all = append(all, c)
		}
		require.NoError(t, db.Exec("UPDATE integrity_alerts SET opened_at = ?", now.Add(-time.Hour)).Error)
		var before []models.IntegrityAlert
		require.NoError(t, db.Order("id").Find(&before).Error)
		require.Len(t, before, files)
		for n := range before { // each opened at a time of its own
			at := now.Add(time.Duration(n-files) * time.Minute)
			require.NoError(t, db.Model(&before[n]).Updates(map[string]any{"opened_at": at}).Error)
		}
		require.NoError(t, db.Order("id").Find(&before).Error)

		updates := 0
		require.NoError(t, db.Callback().Update().After("gorm:update").Register("count", func(tx *gorm.DB) {
			if tx.Statement.Table == "integrity_alerts" {
				updates++
			}
		}))
		for _, c := range all {
			c.Files[0].Flags = []string{contextledger.FlagTags, contextledger.FlagChanged}
		}
		assert.Zero(t, i.files(now, all...))
		assert.Equal(t, 1, updates)
		var after []models.IntegrityAlert
		require.NoError(t, db.Order("id").Find(&after).Error)
		for n := range before {
			before[n].Flags = []string{contextledger.FlagChanged, contextledger.FlagTags}
		}
		assert.Equal(t, before, after, "nothing else changes")
	})
}
