package studio

import (
	"context"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// spendAnomalies is the hub side of spend anomaly detection (TAS-64,
// services/spendanomaly): the hourly rollups, the lifecycle store, the
// outbox publisher (it publishes on the leader only) and the deletion
// subscriber. It runs only with SPEND_ANOMALIES_ENABLED.
type spendAnomalies struct {
	// roller keeps the hourly spend rollups: the leader rolls chat records
	// up by hour (and backfills 35 days in the background); every replica
	// prunes.
	roller        *spendanomaly.Roller
	store         *spendanomaly.Store
	outbox        *spendanomaly.Outbox
	stopDeletions func()
	// notifications is the notification subscriber (nil when off).
	notifications *spendanomaly.Notifications
}

// spendAnomalySubscribers is what the outbox's subscribers need.
type spendAnomalySubscribers struct {
	// notifier is the SMTP-configured notification service (the one
	// services.Service holds never emails).
	notifier spendanomaly.Notifier
	// email is whether SMTP is configured; without it notifications are
	// in-app only.
	email bool
	// audit returns the audit trail once the API attached it.
	audit func() audit.Service
}

// startSpendAnomalies starts spend anomaly detection on bus, or returns nil
// when the feature is off. The notification subscriber (off with
// SPEND_ANOMALIES_NOTIFICATIONS=false) and the audit subscriber run on the
// outbox publisher before each event goes on the bus.
func startSpendAnomalies(conf config.SpendAnomaliesConfig, db *gorm.DB, bus eventbridge.Bus, nodeID string, subs spendAnomalySubscribers) *spendAnomalies {
	if !conf.Enabled {
		return nil
	}
	pub := spendanomaly.SubscribedPublisher{Next: spendanomaly.BusPublisher{Bus: bus}}
	var notifications *spendanomaly.Notifications
	if conf.Notifications && subs.notifier != nil {
		n, err := spendanomaly.NewNotifications(db, subs.notifier, subs.email)
		if err != nil {
			// A broken custom template: detection and events go on, and
			// the log says why nobody is notified.
			logger.Errorf("Spend anomaly notifications are off: %v", err)
		} else {
			notifications = n
			pub.Subscribers = append(pub.Subscribers, n)
		}
	}
	pub.Subscribers = append(pub.Subscribers, &spendanomaly.Audit{Service: subs.audit})
	store := spendanomaly.NewStore(db)
	a := &spendAnomalies{
		roller:        spendanomaly.NewRoller(db),
		store:         store,
		outbox:        spendanomaly.NewOutbox(db, pub, nodeID, store.Written()),
		stopDeletions: store.SubscribeDeletions(context.Background(), bus),
		notifications: notifications,
	}
	a.roller.Start()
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
	// Before the cluster (Studio.Stop stops it after this): the leader
	// lease gates the roller's writes.
	a.roller.Stop()
	if a.notifications != nil {
		a.notifications.Stop()
	}
}
