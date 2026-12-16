package services

import (
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// EdgesWithoutIdentityRequirements lists the edges, other than disconnected
// ones, that would receive a resource of namespace and did not report
// models.EdgeCapabilityIdentityRequirements: they predate identity
// requirements and would serve the resource without them (TAS-123). A
// global resource (namespace "") is served by every edge, a namespaced one
// by the edges of its namespace (under any spelling of it), as
// configuration sync does.
func EdgesWithoutIdentityRequirements(db *gorm.DB, namespace string) ([]OlderProjectEdge, error) {
	q := db.Where("status <> ?", models.EdgeStatusDisconnected)
	if strings.TrimSpace(namespace) != "" {
		q = q.Where("namespace IN ?", models.NamespaceAliases(namespace))
	}
	var found []models.EdgeInstance
	if err := q.Find(&found).Error; err != nil {
		return nil, err
	}
	out := []OlderProjectEdge{}
	for _, e := range found {
		if !e.HasCapability(models.EdgeCapabilityIdentityRequirements) {
			out = append(out, OlderProjectEdge{EdgeID: e.EdgeID, Namespace: e.Namespace, Version: e.Version, Status: e.Status})
		}
	}
	sortProjectEdges(out)
	return out, nil
}
