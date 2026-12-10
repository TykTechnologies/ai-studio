// Command cost-anomaly-subscriber is an AI Studio plugin that subscribes to
// cost.anomaly.opened, the event AI Studio raises when spend anomaly
// detection opens an anomaly, and keeps a summary of each one in plugin KV.
//
// Replace the KV write in handleOpened with your own reaction: page an
// on-call rota, open a ticket, post to a chat channel.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"log"
	"sync"

	"github.com/TykTechnologies/midsommar/v2/pkg/plugin_sdk"
)

//go:embed plugin.manifest.json
var manifestJSON []byte

// topicOpened is raised once per new anomaly. The other topics are
// cost.anomaly.escalated, cost.anomaly.status_changed and
// cost.anomaly.resolved. Plugins may subscribe to cost.anomaly.* but never
// publish it.
const topicOpened = "cost.anomaly.opened"

// schemaVersion is the payload version this plugin reads. A breaking change
// to the payload raises schema_version.
const schemaVersion = 1

// anomalyEvent holds the payload fields this plugin uses. The payload has
// more (contributors, budget, related scopes...); decode what you need.
type anomalyEvent struct {
	SchemaVersion int    `json:"schema_version"`
	EventID       string `json:"event_id"`
	AnomalyID     uint   `json:"anomaly_id"`
	Scope         struct {
		Type       string `json:"type"`
		ID         uint   `json:"id"`
		Name       string `json:"name"`
		ExternalID string `json:"external_id"`
	} `json:"scope"`
	Metric       string   `json:"metric"`
	Currency     string   `json:"currency"`
	Expected     float64  `json:"expected"`
	Actual       float64  `json:"actual"`
	DeviationPct *float64 `json:"deviation_pct"`
	Severity     string   `json:"severity"`
	URL          string   `json:"url"`
}

// summary is what the plugin stores per anomaly.
type summary struct {
	AnomalyID uint    `json:"anomaly_id"`
	Scope     string  `json:"scope"`
	Metric    string  `json:"metric"`
	Currency  string  `json:"currency"`
	Expected  float64 `json:"expected"`
	Actual    float64 `json:"actual"`
	Severity  string  `json:"severity"`
	URL       string  `json:"url"`
}

// CostAnomalySubscriber is the plugin. It declares the studio_ui hook (with
// no UI) so AI Studio starts it at startup, which an event subscriber needs.
type CostAnomalySubscriber struct {
	plugin_sdk.BasePlugin

	mu       sync.Mutex
	services plugin_sdk.ServiceBroker
	subID    string
}

// OnSessionReady subscribes once the session broker, which carries the
// event stream, is up.
func (p *CostAnomalySubscriber) OnSessionReady(ctx plugin_sdk.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.services = ctx.Services
	id, err := ctx.Services.Events().Subscribe(topicOpened, p.handleOpened)
	if err != nil {
		log.Printf("cost-anomaly-subscriber: subscribe to %s: %v", topicOpened, err)
		return
	}
	p.subID = id
}

// OnSessionClosing unsubscribes.
func (p *CostAnomalySubscriber) OnSessionClosing(ctx plugin_sdk.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.subID != "" {
		_ = ctx.Services.Events().Unsubscribe(p.subID)
		p.subID = ""
	}
}

// handleOpened stores a summary under anomaly/<event_id>. With several AI
// Studio replicas, the plugin on every replica receives the event; keying
// by event_id makes the copies write the same key once.
func (p *CostAnomalySubscriber) handleOpened(ev plugin_sdk.Event) {
	var a anomalyEvent
	if err := json.Unmarshal(ev.Payload, &a); err != nil {
		log.Printf("cost-anomaly-subscriber: bad payload for event %s: %v", ev.ID, err)
		return
	}
	if a.SchemaVersion != schemaVersion {
		log.Printf("cost-anomaly-subscriber: skipping event %s with schema_version %d (want %d)", a.EventID, a.SchemaVersion, schemaVersion)
		return
	}
	log.Printf("cost-anomaly-subscriber: anomaly %d opened on %s %d (%s): %s %.2f against %.2f expected, severity %s",
		a.AnomalyID, a.Scope.Type, a.Scope.ID, a.Scope.Name, a.Metric, a.Actual, a.Expected, a.Severity)

	value, err := json.Marshal(summary{
		AnomalyID: a.AnomalyID,
		Scope:     a.Scope.Type + ":" + a.Scope.Name,
		Metric:    a.Metric,
		Currency:  a.Currency,
		Expected:  a.Expected,
		Actual:    a.Actual,
		Severity:  a.Severity,
		URL:       a.URL,
	})
	if err != nil {
		log.Printf("cost-anomaly-subscriber: encode summary: %v", err)
		return
	}
	p.mu.Lock()
	services := p.services
	p.mu.Unlock()
	if _, err := services.KV().Write(context.Background(), "anomaly/"+a.EventID, value, nil); err != nil {
		log.Printf("cost-anomaly-subscriber: store anomaly %d: %v", a.AnomalyID, err)
	}
}

// GetManifest returns the embedded manifest.
func (p *CostAnomalySubscriber) GetManifest() ([]byte, error) {
	return manifestJSON, nil
}

func main() {
	plugin_sdk.Serve(&CostAnomalySubscriber{})
}
