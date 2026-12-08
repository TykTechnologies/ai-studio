package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunValidatesFlags(t *testing.T) {
	for name, o := range map[string]options{
		"no scenario":          {},
		"late flush, not edge": {scenario: "spike", lateFlush: true},
		"replay, not edge":     {scenario: "spike", replay: true},
		"edge without token":   {scenario: "spike", viaEdge: true},
		"api without token":    {scenario: "spike", apiURL: "http://localhost:8080"},
		"bad start":            {scenario: "spike", start: "yesterday"},
		"unknown scenario":     {scenario: "nope"},
	} {
		err := run(context.Background(), o, &bytes.Buffer{})
		assert.Error(t, err, name)
	}
}

func TestStartDayPutsTheEventYesterday(t *testing.T) {
	now := time.Date(2026, 12, 7, 15, 4, 0, 0, time.UTC)
	start, err := startDay("", 28, now)
	require.NoError(t, err)
	assert.Equal(t, time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC), start)
	assert.Equal(t, time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC), start.AddDate(0, 0, 28), "event day")
}

func TestRunDryRunAndWrite(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, run(context.Background(), options{list: true}, &out))
	assert.Contains(t, out.String(), "no_noise")

	out.Reset()
	o := options{scenario: "spike", seed: 3, days: 2, start: "2026-11-02", batch: 100}
	require.NoError(t, run(context.Background(), o, &out))
	assert.Contains(t, out.String(), "evaluate at: 2026-11-04T13:05:00Z")
	assert.Contains(t, out.String(), "dry run")

	// A database Studio has not started on is refused.
	o.db = filepath.Join(t.TempDir(), "empty.db")
	assert.ErrorContains(t, run(context.Background(), o, &out), "no llm_chat_records table")

	o.db = filepath.Join(t.TempDir(), "studio.db")
	db, err := openDB(o.db)
	require.NoError(t, err)
	require.NoError(t, models.InitModels(db))

	// After writing, each instant is evaluated through the harness endpoint.
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer key", r.Header.Get("Authorization"))
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		w.Write([]byte(`{"runs":[]}`))
	}))
	defer srv.Close()
	o.apiURL, o.apiToken = srv.URL, "key"
	out.Reset()
	require.NoError(t, run(context.Background(), o, &out))
	assert.Contains(t, out.String(), "wrote ")
	assert.Equal(t, []string{"POST /api/v1/spend-anomalies/evaluate?at=2026-11-04T13%3A05%3A00Z"}, calls)
	var n int64
	require.NoError(t, db.Model(&models.LLMChatRecord{}).Count(&n).Error)
	assert.Positive(t, n)

	// The same scenario and seed again would double the spend, through
	// either path; the refusal comes before the hub is dialled.
	assert.ErrorContains(t, run(context.Background(), o, &out), "written before")
	o.viaEdge, o.edgeToken, o.grpcAddr = true, "t", "127.0.0.1:1"
	assert.ErrorContains(t, run(context.Background(), o, &out), "written before")
}

// A SQLite path that has its own query string keeps it.
func TestOpenDBKeepsASQLiteQuery(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "q.db") + "?cache=shared")
	require.NoError(t, err)
	require.NoError(t, db.Exec("CREATE TABLE t (x int)").Error)
}
