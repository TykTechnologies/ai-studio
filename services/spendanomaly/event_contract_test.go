package spendanomaly

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xeipuuv/gojsonschema"

	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
)

func ptr[T any](v T) *T { return &v }

// sampleEvent is a representative payload of topic.
func sampleEvent(topic string) EventV1 {
	start := time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC)
	ev := EventV1{
		SchemaVersion: SchemaVersion,
		EventID:       "0b6f3c1e-7d1a-4f4e-9d61-2f1d6c7a9e10",
		AnomalyID:     42,
		Topic:         topic,
		OccurredAt:    start.Add(65 * time.Minute),
		Type:          TypeHourly,
		Status:        StatusOpen,
		Scope:         EventScope{Type: ScopeApp, ID: 7, Name: "Support bot", ExternalID: "apps/support-bot"},
		Window:        EventWindow{Granularity: detect.GranularityHour, Start: start, End: start.Add(time.Hour)},
		Metric:        detect.MetricCost,
		Currency:      "USD",
		Expected:      0.2,
		BandUpper:     1.2,
		Actual:        6.5,
		DeviationPct:  ptr(3150.0),
		Excess:        6.3,
		Severity:      detect.SeverityHigh,
		Confidence:    detect.ConfidenceNormal,
		Driver:        detect.DriverVolume,
		Contributors: []EventContributor{
			{Dimension: "model", Value: "gpt-4o", Expected: 0.1, Actual: 5.9},
			{Dimension: "user", Value: "17", Expected: 0.05, Actual: 0.4},
		},
		RelatedScopes: []RelatedScope{{Type: string(ScopeLLM), ID: 3, Name: "OpenAI"}},
		Budget:        Budget{HasBudget: true, Limit: ptr(500.0), PctUsed: ptr(12.5)},
		Edition:       EditionCommunity,
		URL:           "https://studio.example.com/admin/spend-anomalies/42",
	}
	switch topic {
	case TopicEscalated:
		ev.Severity = detect.SeverityCritical
	case TopicStatusChanged:
		ev.Status = StatusOpen
		ev.Change = &EventChange{Action: ActionMuted, ActorID: 1, Reason: "load test",
			StartsAt: ptr(start), EndsAt: ptr(start.Add(4 * time.Hour))}
	case TopicResolved:
		ev.Type, ev.Status, ev.ResolveReason = TypeEarlySignal, StatusResolved, ResolveProjectionNotMet
		ev.Window = EventWindow{Granularity: detect.GranularityDay, Start: start.Truncate(24 * time.Hour),
			End: start.Truncate(24 * time.Hour).Add(24 * time.Hour), EarlySignal: true}
		ev.Projected = ptr(80.0)
		ev.DeviationPct, ev.NewActivity = nil, true
		ev.Budget = Budget{}
		ev.Contributors, ev.RelatedScopes = nil, nil
		ev.Edition = EditionEnterprise
	}
	return ev
}

func validate(t *testing.T, payload []byte) *gojsonschema.Result {
	t.Helper()
	res, err := gojsonschema.Validate(gojsonschema.NewBytesLoader(SchemaV1), gojsonschema.NewBytesLoader(payload))
	require.NoError(t, err)
	return res
}

// A sample payload of each topic validates against the embedded schema.
func TestEventV1ValidatesForEveryTopic(t *testing.T) {
	require.Len(t, Topics, 4)
	for _, topic := range Topics {
		t.Run(topic, func(t *testing.T) {
			b, err := json.Marshal(sampleEvent(topic))
			require.NoError(t, err)
			res := validate(t, b)
			assert.True(t, res.Valid(), "%v", res.Errors())
		})
	}
}

// The schema rejects fields it does not list (the payload allowlist, EC-36)
// and a wrong schema_version.
func TestSchemaRejectsUnknownFields(t *testing.T) {
	b, err := json.Marshal(sampleEvent(TopicOpened))
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(b, &m))

	m["prompt"] = "secret question"
	extra, _ := json.Marshal(m)
	assert.False(t, validate(t, extra).Valid())

	delete(m, "prompt")
	m["schema_version"] = 2
	wrong, _ := json.Marshal(m)
	assert.False(t, validate(t, wrong).Valid())
}

// EventV1 and the schema list the same fields at every level, and a field is
// required in the schema exactly when it is not omitempty. A change to the
// struct without a schema change (a new schema_version) fails here.
func TestEventV1MatchesSchema(t *testing.T) {
	var schema map[string]any
	require.NoError(t, json.Unmarshal(SchemaV1, &schema))
	compareObject(t, "$", reflect.TypeOf(EventV1{}), schema)
}

var timeType = reflect.TypeOf(time.Time{})

func compareObject(t *testing.T, path string, typ reflect.Type, schema map[string]any) {
	t.Helper()
	props, _ := schema["properties"].(map[string]any)
	require.NotNil(t, props, "%s: schema has no properties", path)
	assert.Equal(t, false, schema["additionalProperties"], "%s: additionalProperties must be false", path)

	required := map[string]bool{}
	if rs, ok := schema["required"].([]any); ok {
		for _, r := range rs {
			required[r.(string)] = true
		}
	}

	var fields []string
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		tag := f.Tag.Get("json")
		name, opts, _ := strings.Cut(tag, ",")
		if name == "" || name == "-" {
			t.Errorf("%s.%s: every payload field needs a json name", path, f.Name)
			continue
		}
		fields = append(fields, name)
		prop, ok := props[name].(map[string]any)
		if !ok {
			t.Errorf("%s.%s: not in the schema", path, name)
			continue
		}
		omit := strings.Contains(opts, "omitempty")
		assert.Equal(t, !omit, required[name], "%s.%s: required in the schema must match not omitempty", path, name)

		ft := f.Type
		for ft.Kind() == reflect.Ptr || ft.Kind() == reflect.Slice {
			if ft.Kind() == reflect.Slice {
				if items, ok := prop["items"].(map[string]any); ok {
					prop = items
				}
			}
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.Struct && ft != timeType {
			compareObject(t, path+"."+name, ft, prop)
		}
	}
	var schemaFields []string
	for k := range props {
		schemaFields = append(schemaFields, k)
	}
	sort.Strings(fields)
	sort.Strings(schemaFields)
	assert.Equal(t, schemaFields, fields, "%s: struct and schema fields differ", path)
}
