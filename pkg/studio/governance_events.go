package studio

import (
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/agentintegrity"
	"github.com/TykTechnologies/midsommar/v2/services/governanceoutbox"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// startGovernanceEvents publishes the events of coding-agent governance (TAS-98)
// from their outbox on bus, after it told the administrators about integrity
// alerts and bypass findings. mailer is nil without a mail server. The returned
// function stops both.
func startGovernanceEvents(db *gorm.DB, bus eventbridge.Bus, nodeID string, mailer agentintegrity.Mailer) (stop func()) {
	var handlers []governanceoutbox.Handler
	notifications, err := agentintegrity.NewNotifications(db, mailer)
	if err != nil {
		// A broken custom template: the events go on, and the log says why nobody
		// is notified.
		logger.Errorf("Notifications of integrity alerts and bypass findings are off: %v", err)
	} else {
		handlers = append(handlers, notifications.Handle)
	}
	outbox := governanceoutbox.New(db, nodeID, append(handlers, governanceoutbox.ToBus(bus))...)
	outbox.Start()
	return func() {
		outbox.Stop()
		notifications.Stop()
	}
}
