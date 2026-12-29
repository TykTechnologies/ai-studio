package models_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The built-in agent types are seeded once, under the ids tokens and
// sign-in clients carry, and a later start keeps what an admin changed.
func TestAgentTypesSeeded_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		var ids []string
		require.NoError(t, db.Model(&models.CatalogAgentType{}).Order("id").Pluck("id", &ids).Error)
		assert.Equal(t, []string{"claude_code", "codex", "copilot", "gemini_cli", "generic", "goose", "grok_build", "opencode"}, ids)

		var claude models.CatalogAgentType
		require.NoError(t, db.First(&claude, "id = ?", models.AgentTypeClaudeCode).Error)
		assert.Equal(t, "Claude Code", claude.Name)
		assert.Equal(t, models.AgentTypeStatusBuiltin, claude.Status)
		assert.Equal(t, models.AgentTypeKindCodingAgent, claude.Kind)
		assert.Nil(t, claude.FirstSeenAt)

		claude.MinVersion, claude.BlockedVersions = "2.1.300", []string{"2.1.301"}
		claude.Detection.UserAgentPattern = "claude-cli/*"
		require.NoError(t, db.Save(&claude).Error)
		require.NoError(t, db.Delete(&models.CatalogAgentType{}, "id = ?", models.AgentTypeGoose).Error)

		require.NoError(t, models.InitModels(db))
		require.NoError(t, models.EnsureAgentTypes(db))
		var all []models.CatalogAgentType
		require.NoError(t, db.Order("id").Find(&all).Error)
		require.Len(t, all, 8, "the missing row is seeded again, the others once")
		assert.Equal(t, "2.1.300", all[0].MinVersion)
		assert.Equal(t, []string{"2.1.301"}, all[0].BlockedVersions)
		assert.Equal(t, models.AgentTypeDetection{UserAgentPattern: "claude-cli/*"}, all[0].Detection)
		for _, a := range all {
			assert.NotEmpty(t, a.Name, a.ID)
		}
	})
}

// An admin or traffic can have made a type before Studio had it built in. It
// becomes built-in and keeps everything else; other types are left alone.
func TestAgentTypesSeeded_ExistingRow_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		seen := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
		becomeBuiltin := []string{models.AgentTypeGrokBuild, models.AgentTypeCopilot, models.AgentTypeGeminiCLI}
		for _, status := range []models.AgentTypeStatus{models.AgentTypeStatusCustom, models.AgentTypeStatusDiscovered} {
			load := func(id string) (row models.CatalogAgentType) {
				require.NoError(t, db.First(&row, "id = ?", id).Error)
				return row
			}
			for _, id := range append(becomeBuiltin, "cursor") {
				require.NoError(t, db.Delete(&models.CatalogAgentType{}, "id = ?", id).Error)
				require.NoError(t, db.Create(&models.CatalogAgentType{ID: id, Kind: models.AgentTypeKindCodingAgent, Name: "Ours", Status: status,
					MinVersion: "1.2", BlockedVersions: []string{"1.3"}, Detection: models.AgentTypeDetection{UserAgentPattern: "ours-*"},
					FirstSeenAt: &seen, LastSeenAt: &seen, LastSeenVersion: "1.4", RequestCount: 7}).Error)
			}
			want := []models.CatalogAgentType{load("cursor")}
			for _, id := range becomeBuiltin {
				row := load(id)
				row.Status = models.AgentTypeStatusBuiltin
				want = append(want, row)
			}

			for range 2 {
				require.NoError(t, models.InitModels(db))
				for _, row := range want {
					assert.Equal(t, row, load(row.ID), status)
				}
			}
		}
	})
}

// A client declares its session id, so the same id under two Apps or two
// users is two sessions; under one App, user and type it is one, the absence
// of an App or user (0) included.
func TestWorkUnitUniquePerAppAndUser_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		create := func(typ models.WorkUnitType, app, user uint, key string) error {
			return db.Create(&models.WorkUnit{Type: typ, AppID: app, UserID: user, ExternalKey: key,
				BindingSource: models.WorkUnitInferred, StartedAt: time.Now()}).Error
		}
		require.NoError(t, create(models.WorkUnitSession, 1, 1, "20261222_1"))
		require.NoError(t, create(models.WorkUnitSession, 1, 2, "20261222_1"), "another user of the App")
		require.NoError(t, create(models.WorkUnitSession, 1, 1, "20261222_2"), "another session")
		require.NoError(t, create(models.WorkUnitSession, 2, 1, "20261222_1"), "another App")
		require.NoError(t, create(models.WorkUnitTurn, 1, 1, "20261222_1"), "another type")
		require.NoError(t, create(models.WorkUnitSession, 0, 0, "20261222_1"), "no App or user")
		assert.Error(t, create(models.WorkUnitSession, 1, 1, "20261222_1"))
		assert.Error(t, create(models.WorkUnitSession, 0, 0, "20261222_1"))
	})
}

func TestDimensionOneValuePerKey_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		create := func(kind models.DimensionRecordKind, id uint, key string) error {
			return db.Create(&models.Dimension{RecordKind: kind, RecordID: id, Key: key, Value: "v",
				Provenance: models.DimensionAsserted}).Error
		}
		require.NoError(t, create(models.DimensionOnChatRecord, 1, "matter"))
		require.NoError(t, create(models.DimensionOnChatRecord, 1, "client"))
		require.NoError(t, create(models.DimensionOnWorkUnit, 1, "matter"))
		assert.Error(t, create(models.DimensionOnChatRecord, 1, "matter"))
	})
}

// A published policy pack version is unique and cannot be changed.
func TestPolicyPackVersionImmutable_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.Create(&models.PolicyPack{ID: "eng", Name: "Engineering"}).Error)
		version := func(v string) *models.PolicyPackVersion {
			return &models.PolicyPackVersion{PackID: "eng", Version: v, Content: `{"a":1}`, Checksum: "c", PublishedBy: 1, PublishedAt: time.Now()}
		}
		v1 := version("1")
		require.NoError(t, db.Create(v1).Error)
		require.NoError(t, db.Create(version("2")).Error)
		assert.Error(t, db.Create(version("1")).Error, "one row per version")

		v1.Content = "{}"
		assert.ErrorIs(t, db.Save(v1).Error, models.ErrPolicyPackVersionImmutable)
		assert.ErrorIs(t, db.Model(&models.PolicyPackVersion{}).Where("pack_id = ?", "eng").
			Update("content", "{}").Error, models.ErrPolicyPackVersionImmutable)
		var got models.PolicyPackVersion
		require.NoError(t, db.First(&got, v1.ID).Error)
		assert.Equal(t, `{"a":1}`, got.Content)
	})
}

// A project expects no agent types unless told to, a row an older build
// wrote included.
func TestProjectExpectedAgentTypes_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		p := &models.Project{Name: "Eng", BudgetCode: "ENG-1"}
		require.NoError(t, db.Create(p).Error)
		load := func() models.Project {
			var got models.Project
			require.NoError(t, db.First(&got, p.ID).Error)
			return got
		}
		got := load()
		assert.Empty(t, got.ExpectedAgentTypes)
		assert.Equal(t, models.ProjectAgentTypeFlag, got.AgentTypeMismatchAction)

		require.NoError(t, db.Exec("UPDATE projects SET expected_agent_types = NULL WHERE id = ?", p.ID).Error)
		assert.Empty(t, load().ExpectedAgentTypes, "a NULL reads as none")

		got.ExpectedAgentTypes = []string{models.AgentTypeCodex}
		got.AgentTypeMismatchAction = models.ProjectAgentTypeRefuse
		require.NoError(t, db.Save(&got).Error)
		got = load()
		assert.Equal(t, []string{models.AgentTypeCodex}, got.ExpectedAgentTypes)
		assert.Equal(t, models.ProjectAgentTypeRefuse, got.AgentTypeMismatchAction)
	})
}

// The agent columns of a chat record round-trip, and a row without them (an
// older build's) reads as unknown, not as zero reasoning tokens.
func TestChatRecordAgentCall_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		n := 42
		call := models.AgentCall{TurnID: "t1", ParentSessionID: "s0", RequestClass: models.RequestClassSubagent,
			Autonomy: models.AutonomySupervised, ReasoningTokens: &n, ManagedPolicyChecksum: "abc",
			AgentTypeMismatch: models.AgentTypeMismatchUnexpected, AgentVersionFlag: models.AgentVersionBelowMin}
		rec := &models.LLMChatRecord{Name: "m", TimeStamp: time.Now(), AgentCall: call}
		require.NoError(t, db.Create(rec).Error)
		var got models.LLMChatRecord
		require.NoError(t, db.First(&got, rec.ID).Error)
		assert.Equal(t, call, got.AgentCall)

		require.NoError(t, db.Exec(`UPDATE llm_chat_records SET turn_id = NULL, parent_session_id = NULL,
			request_class = NULL, autonomy = NULL, reasoning_tokens = NULL, managed_policy_checksum = NULL,
			agent_type_mismatch = NULL, agent_version_flag = NULL WHERE id = ?`, rec.ID).Error)
		got = models.LLMChatRecord{}
		require.NoError(t, db.First(&got, rec.ID).Error)
		assert.Equal(t, models.AgentCall{}, got.AgentCall)
	})
}

// Starting on a schema 78 database adds the tables and columns and leaves
// existing rows with no expectations and nothing known.
func TestCodingAgentContractUpgrade_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		p := &models.Project{Name: "Old", BudgetCode: "OLD-1"}
		require.NoError(t, db.Create(p).Error)
		rec := &models.LLMChatRecord{Name: "old", TotalTokens: 7, TimeStamp: time.Now()}
		require.NoError(t, db.Create(rec).Error)
		for _, table := range []string{"agent_types", "work_units", "dimensions", "policy_pack_versions", "policy_packs"} {
			require.NoError(t, db.Exec("DROP TABLE "+table).Error)
		}
		drop := map[string][]string{
			"projects": {"expected_agent_types", "agent_type_mismatch_action"},
			"llm_chat_records": {"turn_id", "parent_session_id", "request_class", "autonomy", "reasoning_tokens",
				"managed_policy_checksum", "agent_type_mismatch", "agent_version_flag"},
		}
		for table, cols := range drop {
			for _, col := range cols {
				require.NoError(t, db.Exec("ALTER TABLE "+table+" DROP COLUMN "+col).Error)
			}
		}
		pgtest.FreshConnections(t, db)

		require.NoError(t, models.InitModels(db))
		pgtest.FreshConnections(t, db)

		var project models.Project
		require.NoError(t, db.First(&project, p.ID).Error)
		assert.Empty(t, project.ExpectedAgentTypes)
		assert.Equal(t, models.ProjectAgentTypeFlag, project.AgentTypeMismatchAction)
		var got models.LLMChatRecord
		require.NoError(t, db.First(&got, rec.ID).Error)
		assert.Equal(t, 7, got.TotalTokens)
		assert.Equal(t, models.AgentCall{}, got.AgentCall)
		var n int64
		require.NoError(t, db.Model(&models.CatalogAgentType{}).Count(&n).Error)
		assert.EqualValues(t, len(models.BuiltinAgentTypes), n)
	})
}
