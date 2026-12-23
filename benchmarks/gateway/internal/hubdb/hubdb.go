// Package hubdb samples Studio's Postgres during a run: rows written to and
// size of every table, and any gauge a scenario asks for. The report turns
// them into ingest rates, bytes per row and, for partitioned tables, the size
// of each partition.
package hubdb

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Config says what to sample.
type Config struct {
	DSN      string
	Interval time.Duration     // default 5s
	Gauges   map[string]string // name -> query returning one number
	// Settle is waited before the last sample (StatsSettle for a real run).
	Settle time.Duration
}

// StatsSettle covers how late Postgres counts the last writes: a connection
// that goes idle reports them after up to 10 seconds.
const StatsSettle = 12 * time.Second

// Table is a table's running totals. A partition is a table of its own.
type Table struct {
	Inserted int64 `json:"ins"`
	Updated  int64 `json:"upd"`
	Bytes    int64 `json:"bytes"` // with indexes and TOAST
}

// Sample is one line of hub.jsonl. Tables without writes are left out.
type Sample struct {
	T      int64              `json:"t_unix_ns"`
	Tables map[string]Table   `json:"tables,omitempty"`
	Gauges map[string]float64 `json:"gauges,omitempty"`
	Err    string             `json:"err,omitempty"`
}

// Start checks the connection, samples into path until the returned function
// is called, and takes a last sample then.
func Start(ctx context.Context, cfg Config, path string, log func(string, ...any)) (func(), error) {
	if cfg.Interval <= 0 {
		cfg.Interval = 5 * time.Second
	}
	conn, err := pgx.Connect(ctx, cfg.DSN)
	if err != nil {
		// pgx leaves the password out of its errors.
		return nil, fmt.Errorf("hub database: %w", err)
	}
	f, err := os.Create(path)
	if err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	enc := json.NewEncoder(f)
	warned := false
	sample := func() {
		// Its own deadline: a canceled run still gets its last sample.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if conn.IsClosed() {
			if c, err := pgx.Connect(sctx, cfg.DSN); err == nil {
				conn = c
			}
		}
		s := take(sctx, conn, cfg.Gauges)
		if s.Err != "" && !warned {
			warned = true
			log("hub sampler: %s (further errors are recorded in hub.jsonl only)", s.Err)
		}
		_ = enc.Encode(s)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer f.Close()
		defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
		tick := time.NewTicker(cfg.Interval)
		defer tick.Stop()
		for {
			sample()
			select {
			case <-stop:
				time.Sleep(cfg.Settle)
				sample()
				return
			case <-tick.C:
			}
		}
	}()
	return func() { close(stop); wg.Wait() }, nil
}

func take(ctx context.Context, conn *pgx.Conn, gauges map[string]string) Sample {
	s := Sample{T: time.Now().UnixNano(), Tables: map[string]Table{}, Gauges: map[string]float64{}}
	var errs []string
	// The counters only grow, unlike a row count, and cost no scan.
	rows, err := conn.Query(ctx, `SELECT relname, n_tup_ins, n_tup_upd, COALESCE(pg_total_relation_size(relid), 0)
		FROM pg_stat_user_tables WHERE n_tup_ins + n_tup_upd > 0`)
	if err == nil {
		var name string
		var t Table
		_, err = pgx.ForEachRow(rows, []any{&name, &t.Inserted, &t.Updated, &t.Bytes}, func() error {
			s.Tables[name] = t
			return nil
		})
	}
	if err != nil {
		errs = append(errs, "tables: "+err.Error())
	}
	for name, query := range gauges {
		var v *float64
		if err := conn.QueryRow(ctx, query).Scan(&v); err != nil {
			errs = append(errs, name+": "+err.Error())
		} else if v != nil { // NULL: nothing to measure yet
			s.Gauges[name] = *v
		}
	}
	s.Err = strings.Join(errs, "; ")
	return s
}
