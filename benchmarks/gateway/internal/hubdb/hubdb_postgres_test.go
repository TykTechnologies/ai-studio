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

	"github.com/jackc/pgx/v5"
)

func TestSamplesTablesPartitionsAndGauges_Postgres(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if !strings.HasPrefix(dsn, "postgres") {
		t.Skip("DATABASE_URL is not Postgres")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	name := fmt.Sprintf("hubdb_%d", time.Now().UnixNano())
	exec := func(q string) {
		t.Helper()
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE " + name + " (day int, v text) PARTITION BY RANGE (day)")
	defer func() { _, _ = conn.Exec(ctx, "DROP TABLE "+name) }()
	exec("CREATE TABLE " + name + "_1 PARTITION OF " + name + " FOR VALUES FROM (1) TO (2)")
	exec("CREATE TABLE " + name + "_2 PARTITION OF " + name + " FOR VALUES FROM (2) TO (3)")

	path := filepath.Join(t.TempDir(), "hub.jsonl")
	stop, err := Start(ctx, Config{DSN: dsn, Interval: 50 * time.Millisecond, Gauges: map[string]string{
		"rows": "SELECT count(*) FROM " + name, "empty": "SELECT max(day) FROM " + name + " WHERE day > 9", "broken": "SELECT nothing",
	}}, path, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO " + name + " SELECT 2, repeat('x', 500) FROM generate_series(1, 1000)")
	exec("SELECT pg_stat_force_next_flush()")
	exec("SELECT 1")
	time.Sleep(300 * time.Millisecond)
	stop()

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var last Sample
	for sc := bufio.NewScanner(f); sc.Scan(); {
		last = Sample{}
		if err := json.Unmarshal(sc.Bytes(), &last); err != nil {
			t.Fatal(err)
		}
	}
	if got := last.Tables[name+"_2"]; got.Inserted != 1000 || got.Bytes < 500_000 {
		t.Errorf("filled partition: %+v", got)
	}
	if _, ok := last.Tables[name+"_1"]; ok {
		t.Error("a partition without writes is listed")
	}
	if _, ok := last.Gauges["empty"]; ok || last.Gauges["rows"] != 1000 {
		t.Errorf("gauges: %v", last.Gauges)
	}
	if !strings.Contains(last.Err, "broken:") {
		t.Errorf("error of the broken gauge: %q", last.Err)
	}
}

func TestStartReportsAnUnreachableDatabase(t *testing.T) {
	_, err := Start(context.Background(), Config{DSN: "postgres://u:hidden-pw@127.0.0.1:1/x"}, filepath.Join(t.TempDir(), "h"), nil)
	if err == nil || strings.Contains(err.Error(), "hidden-pw") {
		t.Fatalf("err = %v", err)
	}
}
