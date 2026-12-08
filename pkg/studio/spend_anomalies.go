package studio

import (
	"context"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// spendAnomalies is the hub side of spend anomaly detection (TAS-64,
// services/spendanomaly): the lifecycle store, the outbox publisher (it
// publishes on the leader only) and the deletion subscriber. It runs only
// with SPEND_ANOMALIES_ENABLED.
type spendAnomalies struct {
	store         *spendanomaly.Store
	outbox        *spendanomaly.Outbox
	stopDeletions func()
}

// startSpendAnomalies starts spend anomaly detection on bus, or returns nil
// when the feature is off.
func startSpendAnomalies(conf config.SpendAnomaliesConfig, db *gorm.DB, bus eventbridge.Bus, nodeID string) *spendAnomalies {
	if !conf.Enabled {
		return nil
	}
	store := spendanomaly.NewStore(db)
	a := &spendAnomalies{
		store:         store,
		outbox:        spendanomaly.NewOutbox(db, spendanomaly.BusPublisher{Bus: bus}, nodeID, store.Written()),
		stopDeletions: store.SubscribeDeletions(context.Background(), bus),
	}
	a.outbox.Start()
	logger.Info("Spend anomaly detection started")
	return a
}

// stop stops what start started; nil-safe.
func (a *spendAnomalies) stop() {
	if a == nil {
		return
	}
	a.stopDeletions()
	a.outbox.Stop()
}
