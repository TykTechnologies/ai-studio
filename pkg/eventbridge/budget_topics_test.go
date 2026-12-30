package eventbridge_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/services/team_budget"
)

// Every budget alert is on a reserved topic, and nothing else of budget.* is.
func TestBudgetAlertTopicsAreReserved(t *testing.T) {
	for _, topic := range []string{
		budget.TopicIdentityThreshold,
		projects.TopicThreshold, projects.TopicMemberThreshold, projects.TopicOverAllocated,
		team_budget.TopicThreshold, team_budget.TopicOverAllocated,
	} {
		assert.True(t, eventbridge.IsBudgetAlertTopic(topic), topic)
		assert.Contains(t, eventbridge.PluginPublishRefusal(topic), "AI Studio only", topic)
	}
	for _, topic := range []string{eventbridge.BudgetSyncTopic, "budget.teams", "budget.custom"} {
		assert.False(t, eventbridge.IsBudgetAlertTopic(topic), topic)
		assert.Empty(t, eventbridge.PluginPublishRefusal(topic), topic)
	}
}
