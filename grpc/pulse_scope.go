package grpc

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// scopePulseRecords drops the records of an analytics pulse that name an
// App, LLM or tool outside the edge's namespace (E-H4, midsommar-clean-lbm5).
// The hub stores these records and charges their spend to budgets, so an
// edge must report only for objects its snapshot carries: global ones (no
// namespace) and its own namespace's, the same rule as
// getConfigurationSnapshot. namespace is the one the edge's credential is
// for. Deleted objects still count as theirs, so an edge's backlog for an
// App deleted meanwhile is kept. A record naming no object (ID 0) is kept.
// Dropped records are not refused: the edge would only send them again.
// The router id of an attempt (TAS-135 LP4) only attributes the record, so a
// router outside the namespace, or one of an unknown kind, clears the id
// instead of dropping the record.
func (s *ControlServer) scopePulseRecords(ctx context.Context, namespace string, req *pb.AnalyticsPulse) error {
	apps, llms, tools := idSet{}, idSet{}, idSet{}
	modelRouters, semanticRouters := idSet{}, idSet{}
	for _, e := range req.AnalyticsEvents {
		apps.add(e.AppId)
		llms.add(e.LlmId)
		llms.add(e.FailoverFromLlmId)
		if routers := routersOfKind(e.RouterKind, modelRouters, semanticRouters); routers != nil {
			routers.add(e.GetRouterId())
		}
	}
	for _, e := range req.ComplianceEvents {
		apps.add(e.AppId)
		llms.add(e.LlmId)
	}
	for _, tc := range req.ToolCalls {
		tools.add(tc.ToolId)
	}
	for _, c := range []struct {
		ids   idSet
		model any
	}{{apps, &models.App{}}, {llms, &models.LLM{}}, {tools, &models.Tool{}},
		{modelRouters, &models.ModelRouter{}}, {semanticRouters, &models.SemanticRouter{}}} {
		if err := s.markInNamespace(ctx, namespace, c.model, c.ids); err != nil {
			return err
		}
	}

	cleared := 0
	for _, e := range req.AnalyticsEvents {
		if e.GetRouterId() == 0 {
			continue
		}
		if routers := routersOfKind(e.RouterKind, modelRouters, semanticRouters); routers == nil || !routers.ok(e.GetRouterId()) {
			e.RouterId = nil
			cleared++
		}
	}
	if cleared > 0 {
		logger.Log.Warn().Str("edge_id", req.EdgeId).Str("namespace", namespace).Int("cleared", cleared).
			Msg("Analytics pulse router ids outside the edge's namespace or of an unknown kind; router id discarded")
	}

	total := len(req.AnalyticsEvents) + len(req.ComplianceEvents) + len(req.ToolCalls)
	req.AnalyticsEvents = keep(req.AnalyticsEvents, func(e *pb.AnalyticsEvent) bool {
		return apps.ok(e.AppId) && llms.ok(e.LlmId) && llms.ok(e.FailoverFromLlmId)
	})
	req.ComplianceEvents = keep(req.ComplianceEvents, func(e *pb.ComplianceEventProto) bool {
		return apps.ok(e.AppId) && llms.ok(e.LlmId)
	})
	req.ToolCalls = keep(req.ToolCalls, func(tc *pb.ToolCallProto) bool { return tools.ok(tc.ToolId) })
	if dropped := total - len(req.AnalyticsEvents) - len(req.ComplianceEvents) - len(req.ToolCalls); dropped > 0 {
		logger.Log.Warn().Str("edge_id", req.EdgeId).Str("namespace", namespace).Int("dropped", dropped).
			Msg("Analytics pulse records for Apps, LLMs or tools outside the edge's namespace; discarded")
	}
	return nil
}

// routersOfKind is the id set for a router kind, nil for an unknown kind.
func routersOfKind(kind string, modelRouters, semanticRouters idSet) idSet {
	switch kind {
	case "model_router":
		return modelRouters
	case "semantic_router":
		return semanticRouters
	}
	return nil
}

// idSet maps an object ID to whether it is in the edge's namespace.
type idSet map[uint32]bool

func (s idSet) add(id uint32) {
	if id != 0 {
		s[id] = false
	}
}

// ok: no object, or one in the edge's namespace.
func (s idSet) ok(id uint32) bool { return id == 0 || s[id] }

// markInNamespace marks the IDs of model rows that are global or in
// namespace.
func (s *ControlServer) markInNamespace(ctx context.Context, namespace string, model any, ids idSet) error {
	if len(ids) == 0 {
		return nil
	}
	want := make([]uint32, 0, len(ids))
	for id := range ids {
		want = append(want, id)
	}
	var in []uint32
	if err := s.db.WithContext(ctx).Unscoped().Model(model).Where("id IN ?", want).
		Where("(namespace = '' OR namespace = ?)", namespace).Pluck("id", &in).Error; err != nil {
		return status.Error(codes.Unavailable, "namespace lookup failed; retry")
	}
	for _, id := range in {
		ids[id] = true
	}
	return nil
}

func keep[T any](items []T, ok func(T) bool) []T {
	kept := items[:0]
	for _, it := range items {
		if ok(it) {
			kept = append(kept, it)
		}
	}
	return kept
}
