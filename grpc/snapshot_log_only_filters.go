package grpc

import (
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// A filter in log-only mode must never change or refuse anything, and an edge
// that does not report models.EdgeCapabilityLogOnlyFilters would enforce it.
// The configuration is one per namespace, so while a namespace has such an
// edge its snapshot carries no log-only filters at all.

// withholdLogOnlyFilters takes the log-only filters out of a namespace's
// snapshot while one of its edges, other than disconnected ones, would enforce
// them. It remembers the outcome for recheckWithheldFilters.
func (s *ControlServer) withholdLogOnlyFilters(namespace string, snapshot *pb.ConfigurationSnapshot) error {
	withheld := false
	if hasLogOnlyFilters(snapshot) {
		older, err := s.namespaceHasEdgeWithout(namespace, models.EdgeCapabilityLogOnlyFilters)
		if err != nil {
			return fmt.Errorf("failed to read the edges' capabilities: %w", err)
		}
		if withheld = older; withheld {
			removeLogOnlyFilters(snapshot)
		}
	}
	if was, known := s.logOnlyWithheld.Swap(namespace, withheld); withheld && (!known || was != true) {
		logger.Log.Warn().Str("namespace", namespace).
			Msg("Log-only filters are left out of the namespace's edge configuration: one of its edges runs an older release that would enforce them")
	}
	return nil
}

// recheckWithheldFilters rebuilds the configuration of the namespaces whose
// log-only filters are withheld and no longer need to be: an older edge that
// disconnects or is deleted changes no configuration, so nothing else would.
// A namespace this replica has built no snapshot of since it started is built
// once, as its filters may have been withheld before.
func (s *ControlServer) recheckWithheldFilters() {
	var logOnly int64
	if err := s.db.Model(&models.Filter{}).Where("mode = ?", models.FilterModeLogOnly).Count(&logOnly).Error; err != nil {
		logger.Log.Warn().Err(err).Msg("Failed to look for log-only filters")
		return
	}
	if logOnly == 0 {
		return
	}
	for _, namespace := range s.namespacesToRecompute() {
		withheld, known := s.logOnlyWithheld.Load(namespace)
		if known {
			if withheld != true {
				continue
			}
			older, err := s.namespaceHasEdgeWithout(namespace, models.EdgeCapabilityLogOnlyFilters)
			if err != nil {
				logger.Log.Warn().Err(err).Str("namespace", namespace).Msg("Failed to read the edges' capabilities")
				continue
			}
			if older {
				continue
			}
		}
		if _, err := s.checksummedSnapshot(namespace); err != nil {
			logger.Log.Error().Err(err).Str("namespace", namespace).Msg("Failed to rebuild the configuration for its log-only filters")
		}
	}
}

// snapshotForEdge is the namespace's snapshot as the edge edgeID may have it.
// The namespace's own does not count an edge the hub holds as disconnected, or
// does not know; one that asks for its configuration all the same gets it
// without the log-only filters (own) unless it reported that it can run them.
// Its checksum is then the one the namespace has once that edge counts.
func (s *ControlServer) snapshotForEdge(edgeID, namespace string) (snapshot *pb.ConfigurationSnapshot, own bool, err error) {
	snapshot, err = s.getConfigurationSnapshot(namespace)
	if err != nil || !hasLogOnlyFilters(snapshot) {
		return snapshot, false, err
	}
	var edge models.EdgeInstance
	if err := edge.GetByEdgeID(s.db, edgeID); err == nil && edge.HasCapability(models.EdgeCapabilityLogOnlyFilters) {
		return snapshot, false, nil
	}
	// Built again and not cut down: the checksum step has used up the digests
	// that make the checksum of a snapshot with secrets stable.
	snapshot, err = s.buildSnapshot(namespace, true)
	if err != nil {
		return nil, false, err
	}
	s.addKnownFingerprints(models.CanonicalNamespace(namespace), snapshot.ContextLedger)
	return snapshot, true, nil
}

// namespaceHasEdgeWithout reports whether an edge of the namespace, other than
// a disconnected one, did not report capability.
func (s *ControlServer) namespaceHasEdgeWithout(namespace, capability string) (bool, error) {
	edges, err := models.EdgesWithoutCapability(s.db, capability, models.NamespaceAliases(namespace)...)
	return len(edges) > 0, err
}

func hasLogOnlyFilters(snapshot *pb.ConfigurationSnapshot) bool {
	for _, f := range snapshot.Filters {
		if f.Mode == models.FilterModeLogOnly {
			return true
		}
	}
	return false
}

// removeLogOnlyFilters takes the log-only filters out of the snapshot, with
// their attachments to LLMs and tools.
func removeLogOnlyFilters(snapshot *pb.ConfigurationSnapshot) {
	removed := map[uint32]bool{}
	kept := []*pb.FilterConfig{}
	for _, f := range snapshot.Filters {
		if f.Mode == models.FilterModeLogOnly {
			removed[f.Id] = true
			continue
		}
		kept = append(kept, f)
	}
	snapshot.Filters = kept
	attached := func(ids []uint32) []uint32 {
		out := make([]uint32, 0, len(ids))
		for _, id := range ids {
			if !removed[id] {
				out = append(out, id)
			}
		}
		return out
	}
	for _, llm := range snapshot.Llms {
		llm.FilterIds = attached(llm.FilterIds)
	}
	for _, tool := range snapshot.Tools {
		tool.FilterIds = attached(tool.FilterIds)
	}
}
