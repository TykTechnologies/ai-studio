package models

import (
	"slices"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// SettleAppGuardrailCapabilities makes the GuardrailCapability of apps safe to
// send to an edge with the grants (tools, datasources, plugin resources) they
// were loaded with. An App's row is read before its grants, so a tool added in
// between would go out with the capability it cleared. Call it once every grant
// is loaded: it reads the capabilities again, in one query for all the Apps
// attested below acting (per IDsPerQuery of them), and keeps the stricter of
// the two values. An App that is gone, or a failed read, is unattested.
func SettleAppGuardrailCapabilities(db *gorm.DB, apps ...*App) {
	var ids []uint
	for _, a := range apps {
		if guardrails.Capability(a.GuardrailCapability).Effective() != guardrails.CapabilityActing {
			ids = append(ids, a.ID)
		}
	}
	now := make(map[uint]string, len(ids))
	for chunk := range slices.Chunk(ids, IDsPerQuery) {
		var rows []App
		if err := db.Select("id", "guardrail_capability").Where("id IN ?", chunk).Find(&rows).Error; err != nil {
			logger.Log.Warn().Err(err).Int("apps", len(chunk)).Msg("Could not read the guardrail capabilities of Apps again for an edge; sending them as unattested")
			continue
		}
		for _, r := range rows {
			now[r.ID] = r.GuardrailCapability
		}
	}
	for _, a := range apps {
		a.GuardrailCapabilitySettled = true
		loaded, current := guardrails.Capability(a.GuardrailCapability), guardrails.Capability(now[a.ID])
		if loaded.Effective() != guardrails.CapabilityActing && guardrails.Stricter(loaded, current) == current.Effective() {
			a.GuardrailCapability = string(current)
		}
	}
}
