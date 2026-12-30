package eventbridge

import "strings"

// GuardrailAlertTopicPrefix prefixes the topics guardrail alerts are raised
// on (guardrail.alert.<name>). Only Studio's alert publisher raises them,
// after checking the compliance event against its own configuration; plugins
// cannot publish them and the bridge drops them when an edge sends them, so
// a webhook subscribed to an alert receives only checked alerts.
const GuardrailAlertTopicPrefix = "guardrail.alert."

// GuardrailOutcomeTopicPrefix prefixes the topics guardrail outcome events
// are raised on (guardrail.outcome.blocked, .quarantined, .judge_softened;
// services.PublishGuardrailOutcomes). They are reserved like alerts.
const GuardrailOutcomeTopicPrefix = "guardrail.outcome."

// CostAnomalyTopicPrefix prefixes the spend anomaly topics
// (cost.anomaly.opened, .escalated, .status_changed, .resolved;
// services/spendanomaly). Only Studio's lifecycle raises them, from its
// outbox: plugins cannot publish them and the bridge drops them when an edge
// sends them, so notifications, audit and webhooks only see real anomalies.
// The cluster relays them to every replica.
const CostAnomalyTopicPrefix = "cost.anomaly."

// IsCostAnomalyTopic reports a spend anomaly topic.
func IsCostAnomalyTopic(topic string) bool {
	return strings.HasPrefix(topic, CostAnomalyTopicPrefix)
}

// AgentGovernanceTopicPrefix prefixes the coding-agent governance topics
// (pkg/agentgovernance: integrity alerts and bypass findings). They are
// reserved and relayed like the spend anomaly topics.
const AgentGovernanceTopicPrefix = "agent.governance."

// IsAgentGovernanceTopic reports a coding-agent governance topic.
func IsAgentGovernanceTopic(topic string) bool {
	return strings.HasPrefix(topic, AgentGovernanceTopicPrefix)
}

// Prefixes of the budget alert topics (services/budget, services/projects,
// services/team_budget). Only Studio's budget services raise them; they are
// reserved like the spend anomaly topics, and so is budget.sync, which Studio
// sends to edges.
const (
	IdentityBudgetTopicPrefix = "budget.identity."
	ProjectBudgetTopicPrefix  = "budget.project."
	TeamBudgetTopicPrefix     = "budget.team."
)

// IsBudgetAlertTopic reports a budget alert topic.
func IsBudgetAlertTopic(topic string) bool {
	return strings.HasPrefix(topic, IdentityBudgetTopicPrefix) || strings.HasPrefix(topic, ProjectBudgetTopicPrefix) ||
		strings.HasPrefix(topic, TeamBudgetTopicPrefix)
}

// IsBudgetTopic reports a budget topic of Studio's: an alert or budget.sync.
func IsBudgetTopic(topic string) bool {
	return topic == BudgetSyncTopic || IsBudgetAlertTopic(topic)
}

// IsGuardrailAlertTopic reports a guardrail alert topic.
func IsGuardrailAlertTopic(topic string) bool {
	return strings.HasPrefix(topic, GuardrailAlertTopicPrefix)
}

// IsGuardrailTopic reports a topic only Studio may raise: a guardrail alert
// or outcome event.
func IsGuardrailTopic(topic string) bool {
	return IsGuardrailAlertTopic(topic) || strings.HasPrefix(topic, GuardrailOutcomeTopicPrefix)
}

// IsCredentialTopic reports a credential topic: credential.changed
// (CredentialChangedTopic) or oauth.tokens.revoked
// (OAuthTokensRevokedTopic). Only Studio raises them, from its own
// credential and token writes: plugins cannot publish them, on Studio or on
// an edge, and the bridge drops them when an edge sends them. Edges only
// ever drop state on them, but a payload from anywhere else must not reach
// them as Studio's.
func IsCredentialTopic(topic string) bool {
	return topic == CredentialChangedTopic || topic == OAuthTokensRevokedTopic
}

// TokenUserProvisionTopic is the topic of an edge's request to provision a
// user for a verified token subject (tokenauth.UserProvisionTopic, TAS-84
// znqr.27). An edge writes it on its control stream itself, never on its
// event bus, and the hub takes it off the stream before its bus; plugins
// cannot publish it, so they cannot use up the hub's provisioning slots.
const TokenUserProvisionTopic = "tokenauth.user.provision"

// IdentityDenialTopic is the topic of an edge's report of a request refused
// by an assurance or delegation depth requirement (pkg/identityaudit,
// TAS-119). Like TokenUserProvisionTopic, an edge writes it on its control
// stream itself and the hub takes it off the stream before its bus; plugins
// cannot publish it, so they cannot write to the audit trail with it.
const IdentityDenialTopic = "identity.denied"

// PluginPublishRefusal returns why a plugin may not publish an event on
// topic, or "" when it may: guardrail alerts and outcomes, spend anomaly
// events, agent governance events, budget alerts, budget.sync, credential.changed and oauth.tokens.revoked are raised by AI
// Studio only, and tokenauth.user.provision and identity.denied are sent by edges only. Both
// plugin event servers (Studio's and the gateway's) refuse with it.
func PluginPublishRefusal(topic string) string {
	switch {
	case IsCredentialTopic(topic):
		return topic + " is raised by AI Studio only; plugins cannot publish it"
	case IsGuardrailTopic(topic):
		return "topics under " + GuardrailAlertTopicPrefix + " and " + GuardrailOutcomeTopicPrefix + " are raised by AI Studio only; plugins cannot publish them"
	case topic == TokenUserProvisionTopic, topic == IdentityDenialTopic:
		return topic + " is sent by the Microgateway only; plugins cannot publish it"
	case IsCostAnomalyTopic(topic):
		return "topics under " + CostAnomalyTopicPrefix + " are raised by AI Studio only; plugins cannot publish them"
	case IsAgentGovernanceTopic(topic):
		return "topics under " + AgentGovernanceTopicPrefix + " are raised by AI Studio only; plugins cannot publish them"
	case topic == BudgetSyncTopic:
		return topic + " is sent by AI Studio only; plugins cannot publish it"
	case IsBudgetAlertTopic(topic):
		return "topics under " + IdentityBudgetTopicPrefix + ", " + ProjectBudgetTopicPrefix + " and " + TeamBudgetTopicPrefix + " are raised by AI Studio only; plugins cannot publish them"
	}
	return ""
}
