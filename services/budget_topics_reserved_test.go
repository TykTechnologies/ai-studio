package services

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/services/team_budget"
)

// Every budget alert is on a reserved topic, and nothing else of budget.* is.
// Here and not in pkg/eventbridge: a plugin's go.mod follows the tests of the
// packages it uses.
func TestBudgetAlertTopicsAreReserved(t *testing.T) {
	for _, topic := range []string{
		budget.TopicIdentityThreshold,
		projects.TopicThreshold, projects.TopicMemberThreshold, projects.TopicOverAllocated,
		team_budget.TopicThreshold, team_budget.TopicOverAllocated,
	} {
		assert.True(t, eventbridge.IsBudgetAlertTopic(topic), topic)
		assert.Contains(t, eventbridge.PluginPublishRefusal(topic), "AI Studio only", topic)
	}
	assert.False(t, eventbridge.IsBudgetAlertTopic(eventbridge.BudgetSyncTopic))
	assert.Contains(t, eventbridge.PluginPublishRefusal(eventbridge.BudgetSyncTopic), "AI Studio only")
	for _, topic := range []string{"budget.teams", "budget.custom", "budget.sync.done"} {
		assert.False(t, eventbridge.IsBudgetAlertTopic(topic), topic)
		assert.Empty(t, eventbridge.PluginPublishRefusal(topic), topic)
	}
}
