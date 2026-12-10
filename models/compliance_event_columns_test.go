package models

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A compliance event's action and request_id are copied from its metadata
// into columns when it is written, so the compliance counts read columns
// instead of parsing the metadata (midsommar-clean-b1m, -b3e).
func TestComplianceEvent_MetadataColumns(t *testing.T) {
	db := setupTestDB(t)
	require.NoError(t, db.AutoMigrate(&ComplianceEvent{}))

	tests := []struct {
		name, metadata, wantAction, wantRequestID string
	}{
		{"block with request id", `{"action":"block","detector":"prompt_attack","request_id":"tyai_1"}`, "block", "tyai_1"},
		{"redact, no request id", `{"action":"redact"}`, "redact", ""},
		{"no action", `{"detector":"pii"}`, "", ""},
		{"empty", "", "", ""},
		{"not JSON", `not json "action":"block"`, "", ""},
		{"nested action is not the event's", `{"detail":{"action":"block"}}`, "", ""},
		{"client text cannot pose as the action", `{"note":"\"action\":\"block\""}`, "", ""},
		{"not a string", `{"action":1,"request_id":["x"]}`, "", ""},
		{"too long for the column", `{"request_id":"` + strings.Repeat("a", 65) + `"}`, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := ComplianceEvent{AppID: 1, Severity: "warning", Metadata: tt.metadata, TimeStamp: time.Now()}
			require.NoError(t, db.Create(&e).Error)
			var got ComplianceEvent
			require.NoError(t, db.First(&got, e.ID).Error)
			require.NotNil(t, got.Action)
			require.NotNil(t, got.RequestID)
			assert.Equal(t, tt.wantAction, *got.Action)
			assert.Equal(t, tt.wantRequestID, *got.RequestID)
		})
	}

	// A batch insert (the edge pulse's) fills each event.
	batch := []*ComplianceEvent{
		{AppID: 2, Metadata: `{"action":"block","request_id":"tyai_a"}`, TimeStamp: time.Now()},
		{AppID: 2, Metadata: `{"action":"alert","request_id":"tyai_b"}`, TimeStamp: time.Now()},
	}
	require.NoError(t, db.Create(&batch).Error)
	var rows []ComplianceEvent
	require.NoError(t, db.Where("app_id = 2").Order("id").Find(&rows).Error)
	require.Len(t, rows, 2)
	assert.Equal(t, "block", *rows[0].Action)
	assert.Equal(t, "tyai_b", *rows[1].RequestID)

	// A row written before the columns existed reads back NULL.
	require.NoError(t, db.Exec(`INSERT INTO compliance_events (app_id, metadata, time_stamp) VALUES (3, '{"action":"block"}', ?)`, time.Now()).Error)
	var legacy ComplianceEvent
	require.NoError(t, db.Where("app_id = 3").First(&legacy).Error)
	assert.Nil(t, legacy.Action)
	assert.Nil(t, legacy.RequestID)
}
