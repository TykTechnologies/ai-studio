package grpc

import (
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// snapshotCustomAgentTypes is how edges recognise the custom agent types, and
// the built-in ones that were custom before and have a pattern: nil when none
// has one, so the default leaves the checksum as it was.
func snapshotCustomAgentTypes(db *gorm.DB) ([]*pb.CustomAgentTypeConfig, error) {
	var rows []models.CatalogAgentType
	if err := db.Where("status <> ?", models.AgentTypeStatusDiscovered).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	var out []*pb.CustomAgentTypeConfig
	for _, t := range rows {
		if p := t.Detection.UserAgentPattern; p != "" {
			out = append(out, &pb.CustomAgentTypeConfig{AgentType: t.ID, UserAgentPattern: p})
		}
	}
	return out, nil
}
