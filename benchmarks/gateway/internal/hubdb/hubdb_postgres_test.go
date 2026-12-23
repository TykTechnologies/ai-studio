package hubdb

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/jackc/pgx/v5"
)

func TestSamplesTablesPartitionsAndGauges_Postgres(t *testing.T) {
	dsn := pgtest.DSN(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	// A schema of its own: DATABASE_URL may name a database in use.
	schema := fmt.Sprintf("hubdb_test_%d", time.Now().UnixNano())
	table := schema + "_t" // the samples have no schema
	name := schema + "." + table
	exec := func(q string) {
		t.Helper()
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE SCHEMA " + schema)
	defer func() {
		if _, err := conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	exec("CREATE TABLE " + name + " (day int, v text) PARTITION BY RANGE (day)")
	exec("CREATE TABLE " + name + "_1 PARTITION OF " + name + " FOR VALUES FROM (1) TO (2)")
	exec("CREATE TABLE " + name + "_2 PARTITION OF " + name + " FOR VALUES FROM (2) TO (3)")

	path := filepath.Join(t.TempDir(), "hub.jsonl")
	hub, err := Start(ctx, Config{DSN: dsn, Interval: 50 * time.Millisecond, Gauges: map[string]string{
		"rows": "SELECT count(*) FROM " + name, "empty": "SELECT max(day) FROM " + name + " WHERE day > 9", "broken": "SELECT nothing",
		"writes": "INSERT INTO " + name + " VALUES (1, 'gauge') RETURNING day",
	}}, path, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO " + name + " SELECT 2, repeat('x', 500) FROM generate_series(1, 1000)")
	exec("SELECT pg_stat_force_next_flush()")
	exec("SELECT 1")
	hub.LoadEnded("cell")
	hub.Stop()

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var last, loadEnd Sample
	ends := 0
	for sc := bufio.NewScanner(f); sc.Scan(); {
		last = Sample{}
		if err := json.Unmarshal(sc.Bytes(), &last); err != nil {
			t.Fatal(err)
		}
		if last.LoadEnd != "" {
			loadEnd, ends = last, ends+1
		}
	}
	if ends != 1 || loadEnd.LoadEnd != "cell" || loadEnd.Tables[table+"_2"].Inserted != 1000 || last.T <= loadEnd.T {
		t.Errorf("%d samples of the load's end, %+v, before the last at %d", ends, loadEnd, last.T)
	}
	if got := last.Tables[table+"_2"]; got.Inserted != 1000 || got.Bytes < 500_000 {
		t.Errorf("filled partition: %+v", got)
	}
	if _, ok := last.Tables[table+"_1"]; ok {
		t.Error("a partition without writes is listed, or a gauge wrote to it")
	}
	if _, ok := last.Gauges["empty"]; ok || last.Gauges["rows"] != 1000 {
		t.Errorf("gauges: %v", last.Gauges)
	}
	if !strings.Contains(last.Err, "broken:") || !strings.Contains(last.Err, "writes: ERROR: cannot execute INSERT in a read-only transaction") {
		t.Errorf("errors of the broken and the writing gauge: %q", last.Err)
	}
}

func TestStartReportsAnUnreachableDatabase(t *testing.T) {
	_, err := Start(context.Background(), Config{DSN: "postgres://u:hidden-pw@127.0.0.1:1/x"}, filepath.Join(t.TempDir(), "h"), nil)
	if err == nil || strings.Contains(err.Error(), "hidden-pw") {
		t.Fatalf("err = %v", err)
	}
}
