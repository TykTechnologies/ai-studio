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

// EdgesWithoutLogOnlyFilters lists the edges, as
// EdgesWithoutIdentityRequirements does, that did not report
// models.EdgeCapabilityLogOnlyFilters: while one of them is there, no edge of
// its namespace gets a log-only filter.
func (s *EdgeService) EdgesWithoutLogOnlyFilters(ctx context.Context, namespace string) ([]OlderProjectEdge, error) {
	return s.edgesWithoutCapability(ctx, namespace, models.EdgeCapabilityLogOnlyFilters)
}

// edgesWithoutCapability lists the edges, other than disconnected ones, that
// would receive a resource of namespace and did not report capability.
func (s *EdgeService) edgesWithoutCapability(ctx context.Context, namespace, capability string) ([]OlderProjectEdge, error) {
	q := s.db.WithContext(ctx).Where("status <> ?", models.EdgeStatusDisconnected)
	if strings.TrimSpace(namespace) != "" {
		q = q.Where("namespace IN ?", models.NamespaceAliases(namespace))
	}
	var found []models.EdgeInstance
	if err := q.Find(&found).Error; err != nil {
		return nil, err
	}
	out := []OlderProjectEdge{}
	for _, e := range found {
		if !e.HasCapability(capability) {
			out = append(out, OlderProjectEdge{EdgeID: e.EdgeID, Namespace: e.Namespace, Version: e.Version, Status: e.Status})
		}
	}
	sortProjectEdges(out)
	return out, nil
}
