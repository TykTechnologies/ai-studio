package services

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func TestAgentTypeService_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.EnsureAgentTypes(db))
		s := NewAgentTypeService(db, nil)
		seen := time.Now().UTC().Add(-time.Hour)
		require.NoError(t, db.Create(&models.CatalogAgentType{ID: "acme_cli", Kind: models.AgentTypeKindCodingAgent, Name: "acme-cli",
			Status: models.AgentTypeStatusDiscovered, LastSeenAt: &seen, RequestCount: 9}).Error)
		var input *AgentTypeInputError

		list, err := s.List()
		require.NoError(t, err)
		assert.Len(t, list.Types, len(models.BuiltinAgentTypes)+1)
		assert.Equal(t, 1, list.Discovered)
		assert.Equal(t, "acme_cli", list.Types[len(list.Types)-1].ID)

		_, err = s.Update("acme_cli", AgentTypeInput{}, 1)
		require.ErrorAs(t, err, &input, "nothing to change")
		still, err := s.Get("acme_cli")
		require.NoError(t, err)
		assert.Equal(t, models.AgentTypeStatusDiscovered, still.Status)

		// Built-in: version rules only.
		claude, err := s.Update(models.AgentTypeClaudeCode, AgentTypeInput{Name: ptr("Claude Code"), UserAgentPattern: ptr(""), MinVersion: ptr(" 2.1.0 "), BlockedVersions: ptr([]string{"2.1.5", "2.1.5"})}, 1)
		require.NoError(t, err)
		assert.Equal(t, models.AgentTypeStatusBuiltin, claude.Status)
		stored, err := s.Get(models.AgentTypeClaudeCode)
		require.NoError(t, err)
		assert.Equal(t, "2.1.0", stored.MinVersion)
		assert.Equal(t, []string{"2.1.5"}, stored.BlockedVersions)
		assert.Empty(t, stored.Detection.UserAgentPattern)
		for _, in := range []AgentTypeInput{{Name: ptr("Mine")}, {UserAgentPattern: ptr("mine")}} {
			_, err = s.Update(models.AgentTypeClaudeCode, in, 1)
			assert.ErrorAs(t, err, &input)
		}
		assert.ErrorIs(t, s.Delete(models.AgentTypeClaudeCode, 1), ErrAgentTypeBuiltin)
		_, err = s.Create(models.AgentTypeClaudeCode, AgentTypeInput{Name: ptr("x")}, 1)
		assert.ErrorIs(t, err, ErrAgentTypeExists)

		// A type that was custom before it was built-in still has its pattern,
		// which an admin can change, clear and set again.
		require.NoError(t, db.Model(&models.CatalogAgentType{ID: models.AgentTypeGrokBuild}).Select("detection").
			Updates(&models.CatalogAgentType{Detection: models.AgentTypeDetection{UserAgentPattern: "ours"}}).Error)
		_, err = s.Create("copy", AgentTypeInput{Name: ptr("Copy"), UserAgentPattern: ptr("ours")}, 1)
		assert.ErrorAs(t, err, &input, "taken")
		for _, pattern := range []string{"ours-*", "", "ours"} {
			_, err = s.Update(models.AgentTypeGrokBuild, AgentTypeInput{UserAgentPattern: ptr(pattern)}, 1)
			require.NoError(t, err)
			stored, err = s.Get(models.AgentTypeGrokBuild)
			require.NoError(t, err)
			assert.Equal(t, pattern, stored.Detection.UserAgentPattern)
			assert.Equal(t, models.AgentTypeStatusBuiltin, stored.Status)
		}
		for _, id := range []string{models.AgentTypeClaudeCode, models.AgentTypeCodex, models.AgentTypeOpenCode, models.AgentTypeGoose, models.AgentTypeCopilot, models.AgentTypeGeminiCLI} {
			_, err = s.Update(id, AgentTypeInput{UserAgentPattern: ptr("other")}, 1)
			assert.ErrorAs(t, err, &input, id)
		}

		// A discovered type becomes a custom one and keeps its history.
		acme, err := s.Create("acme_cli", AgentTypeInput{Name: ptr("Acme"), UserAgentPattern: ptr("Acme-CLI")}, 1)
		require.NoError(t, err)
		assert.Equal(t, models.AgentTypeStatusCustom, acme.Status)
		acme, err = s.Get("acme_cli")
		require.NoError(t, err)
		assert.Equal(t, "Acme", acme.Name)
		assert.Equal(t, "acme-cli", acme.Detection.UserAgentPattern)
		assert.EqualValues(t, 9, acme.RequestCount)
		require.NotNil(t, acme.LastSeenAt)
		_, err = s.Create("acme_cli", AgentTypeInput{Name: ptr("Again")}, 1)
		assert.ErrorIs(t, err, ErrAgentTypeExists)

		// A field left out keeps its value; traffic's columns are not touched.
		require.NoError(t, db.Model(acme).UpdateColumn("request_count", 20).Error)
		_, err = s.Update("acme_cli", AgentTypeInput{MinVersion: ptr("1.0")}, 1)
		require.NoError(t, err)
		_, err = s.Update("acme_cli", AgentTypeInput{UserAgentPattern: ptr("")}, 1)
		require.NoError(t, err)
		acme, err = s.Get("acme_cli")
		require.NoError(t, err)
		assert.Equal(t, []any{"Acme", "1.0", "", int64(20)}, []any{acme.Name, acme.MinVersion, acme.Detection.UserAgentPattern, acme.RequestCount})
		_, err = s.Update("acme_cli", AgentTypeInput{UserAgentPattern: ptr("acme-cli")}, 1)
		require.NoError(t, err)

		_, err = s.Create("other", AgentTypeInput{Name: ptr("Other"), UserAgentPattern: ptr("acme-cli")}, 1)
		require.ErrorAs(t, err, &input, "taken")
		// A pattern from before an agent was built-in stays with an unrelated
		// change, but cannot be set again.
		old := models.AgentTypeDetection{UserAgentPattern: "copilot*"}
		require.NoError(t, db.Create(&models.CatalogAgentType{ID: "old", Name: "Old", Kind: models.AgentTypeKindCodingAgent, Status: models.AgentTypeStatusCustom, Detection: old}).Error)
		kept, err := s.Update("old", AgentTypeInput{UserAgentPattern: ptr("Copilot*"), MinVersion: ptr("1.0")}, 1)
		require.NoError(t, err)
		assert.Equal(t, []any{"copilot*", "1.0"}, []any{kept.Detection.UserAgentPattern, kept.MinVersion})
		_, err = s.Update("old", AgentTypeInput{UserAgentPattern: ptr("copilot-*")}, 1)
		assert.ErrorAs(t, err, &input)
		assert.ErrorContains(t, err, "built-in")
		require.NoError(t, s.Delete("old", 1))

		// The same for a type that is built-in now; its pattern can be cleared.
		require.NoError(t, db.Model(&models.CatalogAgentType{ID: models.AgentTypeCopilot}).Select("detection").Updates(&models.CatalogAgentType{Detection: old}).Error)
		for _, pattern := range []string{"copilot*", ""} {
			kept, err = s.Update(models.AgentTypeCopilot, AgentTypeInput{UserAgentPattern: ptr(pattern), MinVersion: ptr("1.0")}, 1)
			require.NoError(t, err)
			assert.Equal(t, pattern, kept.Detection.UserAgentPattern)
		}

		_, err = s.Create("other", AgentTypeInput{Name: ptr("Other"), UserAgentPattern: ptr("acme-*")}, 1)
		require.NoError(t, err, "less specific")

		for name, in := range map[string]AgentTypeInput{
			"no name":     {},
			"blank name":  {Name: ptr(" ")},
			"long name":   {Name: ptr(strings.Repeat("a", 256))},
			"regex":       {Name: ptr("x"), UserAgentPattern: ptr("^acme.*$")},
			"common":      {Name: ptr("x"), UserAgentPattern: ptr("python-requests")},
			"built-in":    {Name: ptr("x"), UserAgentPattern: ptr("claude-cli")},
			"min version": {Name: ptr("x"), MinVersion: ptr("latest")},
			"blocked":     {Name: ptr("x"), BlockedVersions: ptr([]string{"1.0", ""})},
			"too many":    {Name: ptr("x"), BlockedVersions: ptr(make([]string, 101))},
		} {
			_, err = s.Create("bad", in, 1)
			assert.ErrorAs(t, err, &input, name)
		}
		for _, id := range []string{"", "Acme", "acme-cli", "_x", "x_", strings.Repeat("a", 65)} {
			_, err = s.Create(id, AgentTypeInput{Name: ptr("x")}, 1)
			assert.ErrorAs(t, err, &input, id)
		}
		_, err = s.Create(strings.Repeat("a", 64), AgentTypeInput{Name: ptr("x")}, 1)
		require.NoError(t, err)

		require.NoError(t, db.Create(&models.AgentPolicyAssignment{AgentType: "other", PackID: "p", PackVersion: "1"}).Error)
		assert.ErrorIs(t, s.Delete("other", 1), ErrAgentTypeAssigned)
		require.NoError(t, s.Delete("acme_cli", 1))
		_, err = s.Get("acme_cli")
		assert.ErrorIs(t, err, ErrAgentTypeNotFound)
		assert.ErrorIs(t, s.Delete("acme_cli", 1), ErrAgentTypeNotFound)
		_, err = s.Update("acme_cli", AgentTypeInput{Name: ptr("x")}, 1)
		assert.ErrorIs(t, err, ErrAgentTypeNotFound)
	})
}

// The limit holds for creates and for promotions, also at the same time.
func TestAgentTypeService_Limit_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		s := NewAgentTypeService(db, nil)
		for i := range models.MaxCustomAgentTypes - 1 {
			_, err := s.Create(fmt.Sprintf("t%d", i), AgentTypeInput{Name: ptr("T")}, 1)
			require.NoError(t, err)
		}
		n := 1
		if e == pgtest.Postgres {
			n = 5
		}
		failed := 0
		for _, err := range pgtest.Concurrently(n, func(i int) error {
			_, err := s.Create(fmt.Sprintf("last%d", i), AgentTypeInput{Name: ptr("L")}, 1)
			return err
		}) {
			if err != nil {
				assert.ErrorIs(t, err, ErrAgentTypeLimit)
				failed++
			}
		}
		assert.Equal(t, n-1, failed)
		require.NoError(t, db.Create(&models.CatalogAgentType{ID: "found", Kind: models.AgentTypeKindCodingAgent, Name: "found", Status: models.AgentTypeStatusDiscovered}).Error)
		_, err := s.Update("found", AgentTypeInput{Name: ptr("Found")}, 1)
		assert.ErrorIs(t, err, ErrAgentTypeLimit)
		_, err = s.Update("t0", AgentTypeInput{Name: ptr("Renamed")}, 1)
		assert.NoError(t, err)
	})
}

// Microgateways use so many patterns and no more, a built-in type's included.
func TestAgentTypeService_PatternLimit(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.EnsureAgentTypes(db))
	s := NewAgentTypeService(db, nil)
	for i := range agentident.MaxCustomAgents {
		_, err := s.Create(fmt.Sprintf("t%d", i), AgentTypeInput{Name: ptr("T"), UserAgentPattern: ptr(fmt.Sprintf("agent-%d", i))}, 1)
		require.NoError(t, err)
	}
	var input *AgentTypeInputError
	_, err := s.Update(models.AgentTypeGrokBuild, AgentTypeInput{UserAgentPattern: ptr("ours")}, 1)
	require.ErrorAs(t, err, &input)
	assert.Contains(t, input.Msg, "Clear the pattern")

	// One that had more before the limit can change and clear them.
	require.NoError(t, db.Model(&models.CatalogAgentType{ID: models.AgentTypeGrokBuild}).Select("detection").
		Updates(&models.CatalogAgentType{Detection: models.AgentTypeDetection{UserAgentPattern: "old"}}).Error)
	for _, pattern := range []string{"changed", ""} {
		for _, id := range []string{"t0", models.AgentTypeGrokBuild} {
			_, err = s.Update(id, AgentTypeInput{UserAgentPattern: ptr(pattern + strings.Repeat("-"+id[:1], len(pattern)/7))}, 1)
			require.NoError(t, err)
		}
	}
	_, err = s.Update(models.AgentTypeGrokBuild, AgentTypeInput{UserAgentPattern: ptr("ours")}, 1)
	assert.NoError(t, err)
	_, err = s.Update("t0", AgentTypeInput{UserAgentPattern: ptr("agent-0")}, 1)
	assert.ErrorAs(t, err, &input)
}

// An admin can make a custom type of every discovered one: its id is one that
// Create accepts.
func TestDiscoveredAgentTypeIDIsAccepted(t *testing.T) {
	const chars = "aZ9_-.~é"
	var names []string
	for _, a := range chars {
		for _, b := range chars {
			for _, n := range []int{0, 1, 61, 62, 63, 64, 100} {
				names = append(names, string(a)+strings.Repeat("x", n)+string(b)+"y", string(a)+strings.Repeat("-", n)+string(b))
			}
		}
	}
	for _, name := range names {
		if id := models.DiscoveredAgentTypeID(name); id != "" {
			assert.Regexp(t, agentTypeIDPattern, id, "%q", name)
		} else {
			assert.NotRegexp(t, "[a-zA-Z0-9]", name)
		}
	}
}
