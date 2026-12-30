// Package agentintegrity tells administrators about integrity alerts of coding
// agents (Enterprise, TAS-110 and TAS-111): the events, and the notifications made
// of them. What opens an alert is in models (StoreToolDefinitions,
// StoreInstructionFiles).
package agentintegrity

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentgovernance"
	"github.com/TykTechnologies/midsommar/v2/services/governanceoutbox"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// page is the alerts' page in the admin UI.
const page = "/admin/integrity-alerts"

const eventBatch = 200

// Record writes an event for each alert of opened, in tx, which opened them. The
// events name Apps, users and sessions by their ids.
func Record(tx *gorm.DB, opened models.IntegrityOpened, now time.Time) error {
	return record(tx, opened, now, config.Get("").SiteURL)
}

func record(tx *gorm.DB, opened models.IntegrityOpened, now time.Time, siteURL string) error {
	add := func(alertID uint, ev agentgovernance.IntegrityAlertV2) error {
		ev.SchemaVersion, ev.Topic, ev.OccurredAt = agentgovernance.IntegrityAlertSchemaVersion, agentgovernance.TopicIntegrityAlertOpened, now.UTC()
		if siteURL != "" {
			ev.URL = strings.TrimRight(siteURL, "/") + link(alertID)
		}
		return governanceoutbox.Add(tx, ev.Topic, alertID, now, func(id string) any {
			ev.EventID = id
			return ev
		})
	}
	// One that a batch opened in several parts is one alert.
	ids := slices.Clone(opened.Alerts)
	slices.Sort(ids)
	for batch := range slices.Chunk(slices.Compact(ids), eventBatch) {
		alerts, _, err := models.ListIntegrityAlerts(tx, models.IntegrityAlertFilter{IDs: batch, NotWatched: true}, 0, len(batch))
		if err != nil {
			return fmt.Errorf("load integrity alerts: %w", err)
		}
		sessions, err := models.FirstIntegrityAlertSessions(tx, batch)
		if err != nil {
			return fmt.Errorf("load sessions of integrity alerts: %w", err)
		}
		for _, a := range alerts {
			s := sessions[a.ID]
			agentType := a.AgentType
			if a.Kind == models.IntegrityInstructionFile {
				agentType = s.AgentType
			}
			if err := add(a.ID, agentgovernance.IntegrityAlertV2{AlertID: a.ID, Kind: string(a.Kind), Namespace: a.Namespace, AgentType: agentType,
				Server: a.Server, Name: a.Name, Flags: a.Flags, AppID: s.AppID, UserID: s.UserID, SessionID: s.SessionID}); err != nil {
				return err
			}
		}
	}
	type limit struct {
		kind      models.IntegrityKind
		namespace string
		appID     uint
	}
	had := map[limit]bool{}
	for _, l := range slices.Backward(opened.TooMany) { // the last one has all flags
		k := limit{l.Kind, l.Namespace, l.AppID}
		if had[k] {
			continue
		}
		had[k] = true
		if err := add(0, agentgovernance.IntegrityAlertV2{Kind: string(l.Kind), Namespace: l.Namespace, Flags: append([]string{agentgovernance.FlagTooMany}, l.Flags...), AppID: l.AppID}); err != nil {
			return err
		}
	}
	return nil
}

// link is the in-app path of an alert, and of the list for 0.
func link(alertID uint) string {
	if alertID == 0 {
		return page
	}
	return page + "/" + strconv.FormatUint(uint64(alertID), 10)
}
