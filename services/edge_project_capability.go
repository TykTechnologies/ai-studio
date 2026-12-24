package services

import (
	"sort"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// OlderProjectEdge is an edge serving project Apps that did not report the
// projects capability (models.EdgeCapabilityProjects), or the personal keys
// capability (ProjectEdgesRefusingPersonalKeys): it refuses
// personal project keys (TAS-79, DESIGN section 9).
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
	older, _, err := s.ProjectEdgesRefusingPersonalKeys(projectID)
	return older, err
}

// ProjectEdgesRefusingPersonalKeys lists the edges serving project Apps that
// refuse personal keys, as OlderProjectEdges does: older are the edges
// without models.EdgeCapabilityProjects; withoutPersonalKeys are the edges
// that reported it but not models.EdgeCapabilityPersonalKeys, which run
// without full credential sync and refuse personal keys with 403
// personal_keys_unavailable while App keys and X-Tyk-Project work.
func (s *EdgeService) ProjectEdgesRefusingPersonalKeys(projectID uint) (older, withoutPersonalKeys []OlderProjectEdge, err error) {
	older, withoutPersonalKeys = []OlderProjectEdge{}, []OlderProjectEdge{}
	found, err := s.projectEdges(projectID)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range found {
		switch {
		case !e.HasCapability(models.EdgeCapabilityProjects):
			older = append(older, olderProjectEdge(e))
		case !e.HasCapability(models.EdgeCapabilityPersonalKeys):
			withoutPersonalKeys = append(withoutPersonalKeys, olderProjectEdge(e))
		}
	}
	sortProjectEdges(older)
	sortProjectEdges(withoutPersonalKeys)
	return older, withoutPersonalKeys, nil
}

// ProjectEdgesWithoutAgentTypes lists the edges serving a project's Apps (as
// OlderProjectEdges does) that ignore its expected agent types: those without
// models.EdgeCapabilityExpectedAgentTypes.
func (s *EdgeService) ProjectEdgesWithoutAgentTypes(projectID uint) ([]OlderProjectEdge, error) {
	found, err := s.projectEdges(projectID)
	if err != nil {
		return nil, err
	}
	out := []OlderProjectEdge{}
	for _, e := range found {
		if !e.HasCapability(models.EdgeCapabilityExpectedAgentTypes) {
			out = append(out, olderProjectEdge(e))
		}
	}
	sortProjectEdges(out)
	return out, nil
}

func olderProjectEdge(e models.EdgeInstance) OlderProjectEdge {
	return OlderProjectEdge{EdgeID: e.EdgeID, Namespace: e.Namespace, Version: e.Version, Status: e.Status}
}

// projectEdges are the edges, other than disconnected ones, that serve an App
// charged to the project (0: any project).
func (s *EdgeService) projectEdges(projectID uint) ([]models.EdgeInstance, error) {
	q := s.db.Model(&models.App{}).Where("project_id IS NOT NULL")
	if projectID != 0 {
		q = q.Where("project_id = ?", projectID)
	}
	var namespaces []string
	if err := q.Distinct().Pluck("namespace", &namespaces).Error; err != nil {
		return nil, err
	}
	if len(namespaces) == 0 {
		return nil, nil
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
	return found, nil
}

func sortProjectEdges(out []OlderProjectEdge) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].EdgeID < out[j].EdgeID
	})
}
