package projects

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// Only a verified type (token, registry) that is not expected is refused, and
// only when the project says so. A declared, detected or missing one is flagged
// whatever the action.
func TestAgentTypeRule_Check(t *testing.T) {
	const flag, refuse = models.ProjectAgentTypeFlag, models.ProjectAgentTypeRefuse
	typ := func(id string, src authidentity.AgentTypeSource) *authidentity.AgentType {
		return &authidentity.AgentType{ID: id, Version: "0.0.1", Source: src}
	}
	expected := []string{"claude_code", "acme"}
	for name, tc := range map[string]struct {
		expected []string
		action   string
		t        *authidentity.AgentType
		flag     models.AgentTypeMismatch
		refused  bool
	}{
		"no list":                       {nil, refuse, typ("codex", authidentity.AgentTypeToken), "", false},
		"no list, no type":              {nil, refuse, nil, "", false},
		"expected":                      {expected, refuse, typ("acme", authidentity.AgentTypeToken), "", false},
		"expected, detected":            {expected, refuse, typ("claude_code", authidentity.AgentTypeDetected), "", false},
		"expected, declared":            {expected, refuse, typ("claude-code", authidentity.AgentTypeDeclared), "", false},
		"other, declared with a dash":   {expected, refuse, typ("co-dex", authidentity.AgentTypeDeclared), models.AgentTypeMismatchUnexpected, false},
		"token id is taken as it is":    {expected, refuse, typ("claude-code", authidentity.AgentTypeToken), models.AgentTypeMismatchUnexpected, true},
		"registry id is taken as it is": {expected, refuse, typ("claude-code", authidentity.AgentTypeRegistry), models.AgentTypeMismatchUnexpected, true},
		"detected id is taken as it is": {expected, refuse, typ("claude-code", authidentity.AgentTypeDetected), models.AgentTypeMismatchUnexpected, false},
		"token, flag":                   {expected, flag, typ("codex", authidentity.AgentTypeToken), models.AgentTypeMismatchUnexpected, false},
		"token, refuse":                 {expected, refuse, typ("codex", authidentity.AgentTypeToken), models.AgentTypeMismatchUnexpected, true},
		"registry, refuse":              {expected, refuse, typ("codex", authidentity.AgentTypeRegistry), models.AgentTypeMismatchUnexpected, true},
		"declared, refuse":              {expected, refuse, typ("codex", authidentity.AgentTypeDeclared), models.AgentTypeMismatchUnexpected, false},
		"detected, refuse":              {expected, refuse, typ("codex", authidentity.AgentTypeDetected), models.AgentTypeMismatchUnexpected, false},
		"no type, refuse":               {expected, refuse, nil, models.AgentTypeMismatchUnknown, false},
		"empty type, refuse":            {expected, refuse, typ("", authidentity.AgentTypeToken), models.AgentTypeMismatchUnknown, false},
		"token, unknown action":         {expected, "drop", typ("codex", authidentity.AgentTypeToken), models.AgentTypeMismatchUnexpected, false},
	} {
		got, refused := AgentTypeRule{Expected: tc.expected, Action: tc.action}.Check(tc.t)
		assert.Equal(t, tc.flag, got, name)
		assert.Equal(t, tc.refused, refused, name)
	}
}
