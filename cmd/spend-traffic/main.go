// Command spend-traffic writes seeded spend scenarios into a Studio database
// for testing spend anomaly detection (TAS-64), directly or through the hub's
// edge analytics receiver, and can then ask Studio to evaluate them.
//
//	spend-traffic --list
//	spend-traffic --scenario spike --seed 1 --db 'postgres://...'
//	spend-traffic --scenario spike --seed 1 --db 'postgres://...' \
//	    --via-edge --grpc localhost:50051 --edge-token "$TOKEN" --late-flush \
//	    --api http://localhost:8080 --api-token "$API_KEY"
//
// Without --db it prints what it would write. --via-edge needs --db as
// well: the sim Apps, LLMs and prices are created there, and the pulses
// refer to their IDs. The evaluate call needs Studio
// started with SPEND_ANOMALIES_ENABLED=true and SPEND_ANOMALIES_TEST_HARNESS=true
// and an administrator's API key. Run it with Studio's TYK_AI_SECRET_KEY in
// the environment, so the sim LLMs' secrets are stored encrypted as Studio
// stores them.
package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/trafficgen"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
)

type options struct {
	list                bool
	scenario            string
	seed                int64
	days                int
	start               string
	owner               uint
	db                  string
	batch               int
	viaEdge             bool
	grpcAddr, edgeToken string
	grpcTLS             bool
	edgeID, bootID      string
	lateFlush, replay   bool
	apiURL, apiToken    string
}

func main() {
	var o options
	flag.BoolVar(&o.list, "list", false, "list the scenarios and exit")
	flag.StringVar(&o.scenario, "scenario", "", "scenario to generate (see --list)")
	flag.Int64Var(&o.seed, "seed", 1, "seed: the same seed and options give the same rows")
	flag.IntVar(&o.days, "days", trafficgen.DefaultDays, "days of history before the event day")
	flag.StringVar(&o.start, "start", "", "first history day, YYYY-MM-DD (UTC; default: days+1 days before today, so the event day is yesterday)")
	flag.UintVar(&o.owner, "owner-id", 0, "user ID that owns the sim Apps (0: none)")
	flag.StringVar(&o.db, "db", "", "Studio database: a postgres:// DSN or a SQLite file path (empty: dry run)")
	flag.IntVar(&o.batch, "batch", trafficgen.DefaultBatchSize, "rows per insert, events per pulse")
	flag.BoolVar(&o.viaEdge, "via-edge", false, "send the records as edge analytics pulses to the hub's gRPC receiver instead of inserting them (--db is still needed: it creates the sim Apps, LLMs and prices)")
	flag.StringVar(&o.grpcAddr, "grpc", "localhost:50051", "hub gRPC address for --via-edge")
	flag.StringVar(&o.edgeToken, "edge-token", os.Getenv("SPEND_TRAFFIC_EDGE_TOKEN"), "edge auth token for --via-edge (env SPEND_TRAFFIC_EDGE_TOKEN)")
	flag.BoolVar(&o.grpcTLS, "grpc-tls", false, "use TLS to the hub")
	flag.StringVar(&o.edgeID, "edge-id", "spend-traffic", "edge ID in the pulses")
	flag.StringVar(&o.bootID, "boot-id", "", "boot ID in the pulses (default: from the scenario and seed; pass a new one to send a scenario again after deleting its records)")
	flag.BoolVar(&o.lateFlush, "late-flush", false, "with --via-edge: hold back the event window's pulses and send them after the evaluation")
	flag.BoolVar(&o.replay, "replay", false, "with --via-edge: send every pulse twice (the hub must store it once)")
	flag.StringVar(&o.apiURL, "api", "", "Studio base URL: evaluate at each of the scenario's instants after writing (needs SPEND_ANOMALIES_TEST_HARNESS=true)")
	flag.StringVar(&o.apiToken, "api-token", os.Getenv("SPEND_TRAFFIC_API_TOKEN"), "administrator API key for --api (env SPEND_TRAFFIC_API_TOKEN)")
	flag.Parse()

	if err := run(context.Background(), o, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "spend-traffic:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, o options, out io.Writer) error {
	if o.list {
		for _, s := range trafficgen.Scenarios() {
			fmt.Fprintf(out, "%-15s %s\n", s.Name, s.Expect)
		}
		return nil
	}
	if o.scenario == "" {
		return fmt.Errorf("--scenario is required (see --list)")
	}
	if (o.lateFlush || o.replay) && !o.viaEdge {
		return fmt.Errorf("--late-flush and --replay need --via-edge")
	}
	if o.viaEdge && o.edgeToken == "" {
		return fmt.Errorf("--via-edge needs --edge-token (the hub's MICROGATEWAY auth token)")
	}
	if o.apiURL != "" && o.apiToken == "" {
		return fmt.Errorf("--api needs --api-token")
	}
	start, err := startDay(o.start, o.days, time.Now())
	if err != nil {
		return err
	}
	ds, err := trafficgen.Generate(o.scenario, trafficgen.Options{Seed: o.seed, Days: o.days, Start: start, OwnerUserID: o.owner})
	if err != nil {
		return err
	}
	describe(out, ds)
	if o.db == "" {
		fmt.Fprintln(out, "dry run: no --db given, nothing written")
		return nil
	}

	db, err := openDB(o.db)
	if err != nil {
		return err
	}
	if !db.Migrator().HasTable("llm_chat_records") {
		return fmt.Errorf("the database has no llm_chat_records table: point --db at a database Studio has started on")
	}

	if !o.viaEdge {
		ids, err := trafficgen.WriteDB(ctx, db, ds, o.batch)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "wrote %d records for %d Apps (team %d)\n", len(ds.Records), len(ids.Apps), ids.Team)
		return evaluate(ctx, o, ds, out)
	}

	ids, err := trafficgen.EnsureFixtures(ctx, db, ds)
	if err != nil {
		return err
	}
	// Written once, as WriteDB: a rerun with another --batch or
	// --late-flush numbers its pulses differently, and the hub would store
	// the pulses whose numbers are new a second time.
	if err := trafficgen.RefuseRewrite(ctx, db, ids); err != nil {
		return err
	}
	send, closeConn, err := dialHub(o)
	if err != nil {
		return err
	}
	defer closeConn()
	popts := trafficgen.PulseOptions{EdgeID: o.edgeID, BootID: o.bootID, BatchSize: o.batch}
	if popts.BootID == "" {
		popts.BootID = trafficgen.DefaultBootID(ds)
	}
	onTime, late := ds.Records, []trafficgen.Record(nil)
	if o.lateFlush {
		onTime, late = ds.Split(ds.EventStart)
	}
	first, err := trafficgen.Pulses(ds, ids, onTime, popts)
	if err != nil {
		return err
	}
	if err := trafficgen.SendPulses(ctx, send, first, o.replay); err != nil {
		return err
	}
	fmt.Fprintf(out, "sent %d records in %d pulses (boot %s)%s\n", len(onTime), len(first), popts.BootID, replayNote(o.replay))
	if err := evaluate(ctx, o, ds, out); err != nil {
		return err
	}
	if len(late) == 0 {
		return nil
	}
	popts.FirstSeq = uint64(len(first)) + 1
	second, err := trafficgen.Pulses(ds, ids, late, popts)
	if err != nil {
		return err
	}
	if err := trafficgen.SendPulses(ctx, send, second, o.replay); err != nil {
		return err
	}
	fmt.Fprintf(out, "late flush: sent %d records from %s on in %d pulses\n", len(late), ds.EventStart.Format(time.RFC3339), len(second))
	return nil
}

func replayNote(replay bool) string {
	if replay {
		return ", each pulse twice"
	}
	return ""
}

// startDay parses --start, or picks the day that puts the event day
// yesterday.
func startDay(s string, days int, now time.Time) (time.Time, error) {
	if s == "" {
		if days == 0 {
			days = trafficgen.DefaultDays
		}
		return now.UTC().Truncate(24*time.Hour).AddDate(0, 0, -(days + 1)), nil
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, fmt.Errorf("--start: want YYYY-MM-DD: %w", err)
	}
	return t, nil
}

func describe(out io.Writer, ds *trafficgen.Dataset) {
	fmt.Fprintf(out, "scenario %s seed %d: %d records from %s, event window %s to %s\n",
		ds.Scenario, ds.Seed, len(ds.Records), ds.Start.Format("2006-01-02"),
		ds.EventStart.Format(time.RFC3339), ds.EventEnd.Format(time.RFC3339))
	fmt.Fprintf(out, "expect: %s\n", ds.Expect)
	fmt.Fprintf(out, "apps: %s\n", strings.Join(ds.Fixtures.Apps, ", "))
	ats := make([]string, len(ds.EvaluateAt))
	for i, at := range ds.EvaluateAt {
		ats[i] = at.Format(time.RFC3339)
	}
	fmt.Fprintf(out, "evaluate at: %s\n", strings.Join(ats, " "))
}

func openDB(dsn string) (*gorm.DB, error) {
	var d gorm.Dialector
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		d = postgres.Open(dsn)
	} else {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		d = sqlite.Open(dsn + sep + "_busy_timeout=10000&_journal_mode=WAL")
	}
	// Studio's gorm config, as the logger package's guard test requires of
	// every connection. This CLI never calls logger.Init, so nothing is logged;
	// a failed statement comes back as the returned error.
	db, err := gorm.Open(d, logger.GetGormConfig())
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	return db, nil
}

func dialHub(o options) (trafficgen.PulseSender, func(), error) {
	creds := insecure.NewCredentials()
	if o.grpcTLS {
		creds = credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	}
	conn, err := grpc.NewClient(o.grpcAddr, grpc.WithTransportCredentials(creds))
	if err != nil {
		return nil, nil, fmt.Errorf("dial hub %s: %w", o.grpcAddr, err)
	}
	client := pb.NewConfigurationSyncServiceClient(conn)
	send := func(ctx context.Context, p *pb.AnalyticsPulse) (*pb.AnalyticsPulseResponse, error) {
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+o.edgeToken)
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return client.SendAnalyticsPulse(ctx, p)
	}
	return send, func() { conn.Close() }, nil
}

// evaluate asks Studio to run the roll-up and evaluation at each of the
// scenario's instants, in order, and prints each run summary.
func evaluate(ctx context.Context, o options, ds *trafficgen.Dataset, out io.Writer) error {
	if o.apiURL == "" {
		return nil
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	for _, at := range ds.EvaluateAt {
		u := strings.TrimRight(o.apiURL, "/") + "/api/v1/spend-anomalies/evaluate?at=" + url.QueryEscape(at.Format(time.RFC3339))
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+o.apiToken)
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("evaluate at %s: %w", at.Format(time.RFC3339), err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("evaluate at %s: %s: %s", at.Format(time.RFC3339), resp.Status, strings.TrimSpace(string(body)))
		}
		fmt.Fprintf(out, "evaluated at %s: %s\n", at.Format(time.RFC3339), strings.TrimSpace(string(body)))
	}
	return nil
}
