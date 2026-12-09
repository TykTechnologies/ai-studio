package services

import (
	"sort"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// OlderProjectEdge is an edge serving project Apps that did not report the
// projects capability (models.EdgeCapabilityProjects): it refuses personal
// project keys (TAS-79, DESIGN section 9).
type OlderProjectEdge struct {
	EdgeID    string `json:"edge_id"`
	Namespace string `json:"namespace"`
	Version   string `json:"version"`
	Status    string `json:"status"`
}

// OlderProjectEdges lists the edges, other than disconnected ones, that
// serve an App charged to a project (projectID 0: any project) and did not
// report models.EdgeCapabilityProjects. A global App (namespace "") is
// served by every edge, a namespaced one by the edges of its namespace, as
// configuration sync does.
func (s *EdgeService) OlderProjectEdges(projectID uint) ([]OlderProjectEdge, error) {
	q := s.db.Model(&models.App{}).Where("project_id IS NOT NULL")
	if projectID != 0 {
		q = q.Where("project_id = ?", projectID)
	}
	var namespaces []string
	if err := q.Distinct().Pluck("namespace", &namespaces).Error; err != nil {
		return nil, err
	}
	if len(namespaces) == 0 {
		return []OlderProjectEdge{}, nil
	}
	edges := s.db.Where("status <> ?", models.EdgeStatusDisconnected)
	global := false
	for _, ns := range namespaces {
		global = global || ns == ""
	}
	if !global {
		edges = edges.Where("namespace IN ?", namespaces)
	}
	var found []models.EdgeInstance
	if err := edges.Find(&found).Error; err != nil {
		return nil, err
	}
	out := []OlderProjectEdge{}
	for _, e := range found {
		if e.HasCapability(models.EdgeCapabilityProjects) {
			continue
		}
		out = append(out, OlderProjectEdge{EdgeID: e.EdgeID, Namespace: e.Namespace, Version: e.Version, Status: e.Status})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].EdgeID < out[j].EdgeID
	})
	return out, nil
}
