// Command tooldecisions uploads synthetic decisions of tool rules to Studio at
// a fixed rate, as tyk-ai does for many developers. See README.md.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/services/toolrules"
)

// seededUsers is how many developers seed.sql creates.
const seededUsers = 10000

type options struct {
	url       string
	rate      float64
	batch     int
	users     int
	inflight  int
	duration  time.Duration
	deny, gap float64
	oneUser   bool
}

type result struct {
	status  int // 0: no answer
	out     toolrules.Result
	latency time.Duration // from when the request was due
	lag     time.Duration // how late it was sent
}

func main() {
	var o options
	flag.StringVar(&o.url, "url", "http://localhost:8080", "Studio")
	flag.Float64Var(&o.rate, "rate", 579, "decisions per second")
	flag.IntVar(&o.batch, "batch", 60, "decisions per upload")
	flag.IntVar(&o.users, "users", seededUsers, "developers, each with a token from seed.sql")
	flag.IntVar(&o.inflight, "inflight", 2000, "uploads at a time; more are counted as not sent")
	flag.DurationVar(&o.duration, "for", time.Minute, "how long")
	flag.Float64Var(&o.deny, "deny", 0.01, "share of denied calls")
	flag.Float64Var(&o.gap, "gap", 0.32, "share of calls that the rules could not decide in full")
	flag.BoolVar(&o.oneUser, "one-user", false, "all uploads are of one developer")
	flag.Parse()
	if o.rate <= 0 || o.inflight < 1 {
		log.Fatal("-rate and -inflight must be above 0")
	}
	if o.batch < 1 || o.batch > toolrules.MaxBatch {
		log.Fatalf("-batch must be from 1 to %d", toolrules.MaxBatch)
	}
	if o.users < 1 || o.users > seededUsers {
		log.Fatalf("-users must be from 1 to %d, the developers in seed.sql", seededUsers)
	}
	if err := run(o); err != nil {
		log.Fatal(err)
	}
}

func run(o options) error {
	client := &http.Client{Timeout: time.Minute, Transport: &http.Transport{MaxIdleConnsPerHost: o.inflight, MaxConnsPerHost: o.inflight}}
	uploads := o.rate / float64(o.batch)
	var (
		mu      sync.Mutex
		results []result
		notSent int
		wg      sync.WaitGroup
	)
	slots := make(chan struct{}, o.inflight)
	start := time.Now()
	due := start
	for {
		// Open loop with random gaps: a slow Studio does not slow the uploads
		// down, and is charged for the queue it makes.
		due = due.Add(time.Duration(rand.ExpFloat64() / uploads * float64(time.Second)))
		if due.Sub(start) > o.duration {
			break
		}
		time.Sleep(time.Until(due))
		select {
		case slots <- struct{}{}:
		default:
			notSent++
			continue
		}
		user := 1 + rand.IntN(o.users)
		if o.oneUser {
			user = 1
		}
		wg.Add(1)
		go func(due time.Time) {
			defer wg.Done()
			defer func() { <-slots }()
			body, err := json.Marshal(map[string]any{"decisions": decisions(o, user, time.Now())})
			if err != nil {
				log.Fatal(err)
			}
			r := result{lag: time.Since(due)}
			r.status, r.out = upload(client, o, user, body)
			r.latency = time.Since(due)
			mu.Lock()
			defer mu.Unlock()
			results = append(results, r)
		}(due)
	}
	wg.Wait()
	report(o, results, notSent, time.Since(start))
	return nil
}

func upload(client *http.Client, o options, user int, body []byte) (status int, out toolrules.Result) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, o.url+"/x/codex/tool-rules/decisions", bytes.NewReader(body))
	if err != nil {
		log.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", fmt.Sprintf("Bearer load-test-%d", user))
	res, err := client.Do(req)
	if err != nil {
		return 0, out
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, out
	}
	if res.StatusCode == http.StatusOK {
		if err := json.Unmarshal(raw, &out); err != nil {
			log.Fatalf("%s: %v", raw, err)
		}
	}
	return res.StatusCode, out
}

// decisions are the calls of one developer's session in the last hour.
func decisions(o options, user int, now time.Time) []toolrules.Decision {
	out := make([]toolrules.Decision, o.batch)
	session := fmt.Sprintf("%08x-0000-4000-8000-%012x", now.Unix()/3600, user)
	for i := range out {
		d := toolrules.Decision{
			ID: fmt.Sprintf("%016x%016x", rand.Uint64(), rand.Uint64()), SessionID: session,
			// Not before today, which has the first partition in a new database.
			DecidedAt: now.Add(-time.Duration(rand.Int64N(int64(min(time.Hour, now.Sub(now.UTC().Truncate(24*time.Hour))+1))))),
		}
		switch k := rand.Float64(); {
		case k < 0.80:
			d.ToolKind = "shell"
		case k < 0.90:
			d.ToolKind = "read"
		case k < 0.95:
			d.ToolKind = "write"
		default:
			d.ToolKind, d.MCPServer, d.Tool = "mcp", "github", "search_issues"
		}
		switch k := rand.Float64(); {
		case k < o.deny:
			d.Outcome, d.Mode, d.PackID, d.PackVersion, d.RuleID = "deny", "enforce", "engineering-default", "1.4.0", "no-force-push"
		case k < o.deny+o.gap:
			d.Gap = "not_evaluable"
		case k < o.deny+o.gap+0.3:
			d.Outcome, d.Mode, d.PackID, d.PackVersion, d.RuleID = "allow", "enforce", "engineering-default", "1.4.0", "allow-tests"
		}
		out[i] = d
	}
	return out
}

func report(o options, results []result, notSent int, took time.Duration) {
	statuses, sum := map[int]int{}, toolrules.Result{}
	var latency, lag []time.Duration
	for _, r := range results {
		statuses[r.status]++
		sum.Stored += r.out.Stored
		sum.NotKept += r.out.NotKept
		sum.Refused += r.out.Refused
		lag = append(lag, r.lag)
		if r.status == http.StatusOK {
			latency = append(latency, r.latency)
		}
	}
	slices.Sort(latency)
	slices.Sort(lag)
	at := func(d []time.Duration, q float64) string {
		if len(d) == 0 {
			return "-"
		}
		return d[min(len(d)-1, int(q*float64(len(d))))].Round(100 * time.Microsecond).String()
	}
	var answers []string
	for s, n := range statuses {
		answers = append(answers, fmt.Sprintf("%d:%d", s, n))
	}
	slices.Sort(answers)
	fmt.Fprintf(os.Stdout, "rate=%.0f/s batch=%d gap=%.2f | stored=%d (%.0f/s) not_kept=%d refused=%d answers=%s not_sent=%d | upload p50=%s p95=%s p99=%s max=%s | sent late p99=%s\n",
		o.rate, o.batch, o.gap, sum.Stored, float64(sum.Stored)/took.Seconds(), sum.NotKept, sum.Refused, strings.Join(answers, ","), notSent,
		at(latency, .5), at(latency, .95), at(latency, .99), at(latency, 1), at(lag, .99))
}
