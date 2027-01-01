package services

import (
	"context"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// EdgesWithoutIdentityRequirements lists the edges, other than disconnected
// ones, that would receive a resource of namespace and did not report
// models.EdgeCapabilityIdentityRequirements: they predate identity
// requirements and would serve the resource without them (TAS-123). A
// global resource (namespace "") is served by every edge, a namespaced one
// by the edges of its namespace (under any spelling of it), as
// configuration sync does.
func (s *EdgeService) EdgesWithoutIdentityRequirements(ctx context.Context, namespace string) ([]OlderProjectEdge, error) {
	return s.edgesWithoutCapability(ctx, namespace, models.EdgeCapabilityIdentityRequirements)
}

// EdgesWithoutIdentityRateLimits lists the edges, as
// EdgesWithoutIdentityRequirements does, that did not report
// models.EdgeCapabilityIdentityRateLimits: they skip a rate limit rule that
// uses the signed-in user or the agent type.
func (s *EdgeService) EdgesWithoutIdentityRateLimits(ctx context.Context, namespace string) ([]OlderProjectEdge, error) {
	return s.edgesWithoutCapability(ctx, namespace, models.EdgeCapabilityIdentityRateLimits)
}

// EdgesWithoutIdentityBudgets lists the edges, other than disconnected ones,
// that did not report models.EdgeCapabilityIdentityBudgets: they do not
// enforce budgets per signed-in user and per agent type, which cover every
// namespace.
func (s *EdgeService) EdgesWithoutIdentityBudgets(ctx context.Context) ([]OlderProjectEdge, error) {
	return s.edgesWithoutCapability(ctx, "", models.EdgeCapabilityIdentityBudgets)
}

// EdgesWithoutSessionCaps lists the edges, other than disconnected ones, that
// did not report models.EdgeCapabilitySessionCaps: they do not enforce spend
// caps per coding session.
func (s *EdgeService) EdgesWithoutSessionCaps(ctx context.Context) ([]OlderProjectEdge, error) {
	return s.edgesWithoutCapability(ctx, "", models.EdgeCapabilitySessionCaps)
}

// EdgesWithoutSessionClassCaps lists the edges, as EdgesWithoutSessionCaps does,
// that did not report models.EdgeCapabilitySessionClassCaps: they do not enforce
// caps for autonomous sessions.
func (s *EdgeService) EdgesWithoutSessionClassCaps(ctx context.Context) ([]OlderProjectEdge, error) {
	return s.edgesWithoutCapability(ctx, "", models.EdgeCapabilitySessionClassCaps)
}

// EdgesWithoutBudgetDowngrade lists the edges, as
// EdgesWithoutIdentityRequirements does, that did not report
// models.EdgeCapabilityBudgetDowngrade: they refuse requests that should go on
// with a cheaper model, or serve them without any limit.
func (s *EdgeService) EdgesWithoutBudgetDowngrade(ctx context.Context, namespace string) ([]OlderProjectEdge, error) {
	return s.edgesWithoutCapability(ctx, namespace, models.EdgeCapabilityBudgetDowngrade)
}

// EdgesWithoutLogOnlyFilters lists the edges, as
// EdgesWithoutIdentityRequirements does, that did not report
// models.EdgeCapabilityLogOnlyFilters: while one of them is there, no edge of
// its namespace gets a log-only filter.
func (s *EdgeService) EdgesWithoutLogOnlyFilters(ctx context.Context, namespace string) ([]OlderProjectEdge, error) {
	return s.edgesWithoutCapability(ctx, namespace, models.EdgeCapabilityLogOnlyFilters)
}

// EdgesWithoutLogOnlyBudgets lists the edges, as
// EdgesWithoutIdentityRequirements does, that did not report
// models.EdgeCapabilityLogOnlyBudgets: they enforce a budget that is put in
// log-only mode until they get their configuration again, and do not enforce
// one that is switched back until then either.
func (s *EdgeService) EdgesWithoutLogOnlyBudgets(ctx context.Context, namespace string) ([]OlderProjectEdge, error) {
	return s.edgesWithoutCapability(ctx, namespace, models.EdgeCapabilityLogOnlyBudgets)
}

// edgesWithoutCapability lists the edges, other than disconnected ones, that
// would receive a resource of namespace and did not report capability.
func (s *EdgeService) edgesWithoutCapability(ctx context.Context, namespace, capability string) ([]OlderProjectEdge, error) {
	var namespaces []string // all: a global resource goes to every edge
	if strings.TrimSpace(namespace) != "" {
		namespaces = models.NamespaceAliases(namespace)
	}
	found, err := models.EdgesWithoutCapability(s.db.WithContext(ctx), capability, namespaces...)
	if err != nil {
		return nil, err
	}
	out := []OlderProjectEdge{}
	for _, e := range found {
		out = append(out, OlderProjectEdge{EdgeID: e.EdgeID, Namespace: e.Namespace, Version: e.Version, Status: e.Status})
	}
	sortProjectEdges(out)
	return out, nil
}
