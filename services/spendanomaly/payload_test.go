package spendanomaly

import (
	"encoding/json"
	"sort"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// payloadFields is every field a cost.anomaly.* payload may carry. A new
// field is a deliberate change of this list (and of the schema): anomaly
// numbers, scope snapshots and links only, never prompt or response content
// or credentials (EC-36).
var payloadFields = map[string][]string{
	"":               {"schema_version", "event_id", "anomaly_id", "topic", "occurred_at", "type", "status", "resolve_reason", "scope", "window", "metric", "currency", "expected", "band_upper", "actual", "projected", "deviation_pct", "new_activity", "excess", "severity", "confidence", "driver", "contributors", "related_scopes", "budget", "change", "edition", "url"},
	"scope":          {"type", "id", "name", "external_id"},
	"window":         {"granularity", "start", "end", "early_signal"},
	"contributors":   {"dimension", "value", "verification", "expected", "actual"},
	"related_scopes": {"type", "id", "name"},
	"budget":         {"has_budget", "limit", "pct_used"},
	"change":         {"action", "actor_id", "reason", "starts_at", "ends_at"},
}

func fieldsOf(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestPayloadFieldAllowlist(t *testing.T) {
	s := &Store{siteURL: func() string { return "https://studio.example.com" }, edition: EditionEnterprise}
	starts := t0
	ends := t0.Add(time.Hour)
	dev := 650.0
	a := &models.SpendAnomaly{
		ID: 3, ScopeType: "app", ScopeID: 7, ScopeName: "Support bot", ScopeExternalID: "apps/support",
		Currency: "USD", Metric: "cost", Type: models.SpendAnomalyTypeEarlySignal, Granularity: "day",
		WindowStart: t0.Truncate(24 * time.Hour), WindowEnd: t0.Truncate(24 * time.Hour).Add(24 * time.Hour),
		Status: models.SpendAnomalyStatusResolved, ResolveReason: models.SpendResolveManual,
		Severity: "high", Confidence: "normal", Expected: 2000, BandUpper: 12000, Actual: 15000, Projected: 30000,
		DeviationPct: &dev, Excess: 13000, Driver: "mix",
		Contributors:  []Contributor{{Dimension: DimOnBehalfOf, Value: "jane", Verification: "declared", Expected: 1000, Actual: 14000}},
		RelatedScopes: []RelatedScope{{Type: "llm", ID: 2, Name: "OpenAI"}},
		Budget:        &Budget{HasBudget: true, Limit: ptr(100.0), PctUsed: ptr(30.0)},
	}
	ev := s.payload(a, "id-1", TopicResolved, &EventChange{Action: ActionResolved, ActorID: 1, Reason: "r", StartsAt: &starts, EndsAt: &ends}, t0)
	body, err := json.Marshal(ev)
	require.NoError(t, err)
	res := validate(t, body)
	require.True(t, res.Valid(), "%v", res.Errors())

	var m map[string]any
	require.NoError(t, json.Unmarshal(body, &m))
	assert.ElementsMatch(t, payloadFields[""], fieldsOf(m))
	for field, want := range payloadFields {
		if field == "" {
			continue
		}
		switch v := m[field].(type) {
		case map[string]any:
			assert.Subset(t, want, fieldsOf(v), field)
		case []any:
			require.NotEmpty(t, v, field)
			assert.Subset(t, want, fieldsOf(v[0].(map[string]any)), field)
		default:
			t.Fatalf("%s: unexpected %T", field, v)
		}
	}
	assert.Equal(t, "https://studio.example.com/admin/spend-anomalies/3", ev.URL, "url uses SITE_URL")
	assert.InDelta(t, 3.0, *ev.Projected, 1e-9)
	assert.Equal(t, EditionEnterprise, ev.Edition)
	assert.Equal(t, "declared", ev.Contributors[0].Verification)
}

// The url is empty unless SITE_URL is an absolute http(s) URL.
func TestAnomalyURL(t *testing.T) {
	for site, want := range map[string]string{
		"https://studio.example.com/":    "https://studio.example.com/admin/spend-anomalies/9",
		"http://localhost:3000":          "http://localhost:3000/admin/spend-anomalies/9",
		"https://example.com/ai-studio/": "https://example.com/ai-studio/admin/spend-anomalies/9",
		"":                               "",
		"studio.example.com":             "",
		"ftp://studio.example.com":       "",
		"https://":                       "",
		"://bad":                         "",
	} {
		assert.Equal(t, want, anomalyURL(site, 9), site)
	}
}

// The event's schema allows 3 contributors: the largest project and agent type,
// which follow the top 3 on the anomaly, stay out of it.
func TestPayloadLeavesOutProjectAndAgentType(t *testing.T) {
	s := &Store{edition: EditionCommunity, siteURL: func() string { return "" }}
	a := &models.SpendAnomaly{
		ID: 1, ScopeType: "llm", ScopeID: 2, ScopeName: "OpenAI", Currency: "USD", Metric: "cost",
		Type: "hourly", Granularity: "hour", WindowStart: t0, WindowEnd: t0.Add(time.Hour),
		Status: "open", Severity: "high", Confidence: "normal", Driver: "volume",
		Contributors: []Contributor{
			{Dimension: DimApp, Value: "a", Actual: 30000}, {Dimension: DimModel, Value: "m", Actual: 20000}, {Dimension: DimUser, Value: "17", Actual: 10000},
			{Dimension: DimProject, Value: "Apollo", ID: "5", Actual: 30000}, {Dimension: DimAgentType, Value: "Codex", ID: "codex", Actual: 30000},
		},
	}
	ev := s.payload(a, "id-1", TopicOpened, nil, t0)
	assert.Equal(t, []EventContributor{{Dimension: DimApp, Value: "a", Actual: 3}, {Dimension: DimModel, Value: "m", Actual: 2}, {Dimension: DimUser, Value: "17", Actual: 1}}, ev.Contributors)
	body, err := json.Marshal(ev)
	require.NoError(t, err)
	res := validate(t, body)
	assert.True(t, res.Valid(), "%v", res.Errors())
}

// An anomaly without contributors, related scopes or budget still carries
// arrays and an object, and new activity has a null deviation.
func TestPayloadEmptyParts(t *testing.T) {
	s := &Store{siteURL: func() string { return "" }, edition: EditionCommunity}
	a := &models.SpendAnomaly{ID: 1, ScopeType: "org", Currency: "USD", Metric: "tokens", Type: "hourly",
		Granularity: "hour", WindowStart: t0, WindowEnd: t0.Add(time.Hour), Status: "open",
		Severity: "medium", Confidence: "low", Actual: 120000, Excess: 120000}
	ev := s.payload(a, "id", TopicOpened, nil, t0)
	body, err := json.Marshal(ev)
	require.NoError(t, err)
	res := validate(t, body)
	require.True(t, res.Valid(), "%v", res.Errors())
	assert.True(t, ev.NewActivity)
	assert.Nil(t, ev.DeviationPct)
	assert.Equal(t, []EventContributor{}, ev.Contributors)
	assert.Equal(t, []RelatedScope{}, ev.RelatedScopes)
	assert.Equal(t, 120000.0, ev.Excess, "token counts are not scaled")
	assert.Empty(t, ev.URL)
	assert.Empty(t, ev.ResolveReason)
}
