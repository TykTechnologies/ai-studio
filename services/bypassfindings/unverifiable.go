package bypassfindings

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The credentials with which an agent's calls can never have a verified policy:
// only the token of a coding agent's sign-in names one.
const (
	CredentialAppKey        = "app_key"        // an App's or a user's key, or what an auth plugin accepted
	CredentialExternalToken = "external_token" // of a trusted issuer, or a workload's identity document
)

// credentialsSQL are the credential types of each.
var credentialsSQL = "CASE WHEN credential_type IN ('" + string(authidentity.CredentialAppSecret) + "', '" + string(authidentity.CredentialAPIKey) + "') THEN '" + CredentialAppKey + "' ELSE '" + CredentialExternalToken + "' END"

var unverifiable = []authidentity.CredentialType{authidentity.CredentialAppSecret, authidentity.CredentialAPIKey,
	authidentity.CredentialJWT, authidentity.CredentialSVIDJWT, authidentity.CredentialSVIDX509, authidentity.CredentialMTLS}

// A client can name any agent type, so there is a limit to how many are read of a
// day, and how many are returned.
const (
	maxTypesADay = 500
	maxCalls     = 50
)

// UnverifiableCalls are the calls of an agent type with one of these credentials.
type UnverifiableCalls struct {
	Credential string
	// AgentType is what the client says or the gateway detected, as an id of the
	// agent type catalog.
	AgentType string
	Calls     int64
	LastOn    time.Time // a UTC day
}

// UnverifiableCount is what was counted in the UTC days [From, To), the most calls
// first. They are no findings.
type UnverifiableCount struct {
	Calls    []UnverifiableCalls
	From, To time.Time
	At       time.Time // when they were counted
	// More says that some are left out.
	More bool
}

const (
	countTime  = 10 * time.Minute
	firstWait  = 500 * time.Millisecond
	countPause = time.Minute // after a count that failed
)

// UnverifiableCounts keeps the count of the day. With millions of calls a week it
// takes many seconds, so nobody waits for it, and it runs once a day at most, when
// someone asks. The zero value is ready to use.
type UnverifiableCounts struct {
	mu       sync.Mutex
	last     *UnverifiableCount
	counting chan struct{} // closed at the end, nil if none runs
	err      error         // of the last count
	failedAt time.Time
	cancel   context.CancelFunc // ends the count that runs
	stopped  bool
}

// Stop ends the count that runs, and no other one starts.
func (u *UnverifiableCounts) Stop() {
	u.mu.Lock()
	u.stopped = true
	counting := u.counting
	if counting != nil {
		u.cancel()
	}
	u.mu.Unlock()
	if counting == nil {
		return
	}
	select {
	case <-counting:
	case <-time.After(stopWait):
		logger.Warnf("Count agent calls without a sign-in: stopping timed out")
	}
}

// Get returns the count of the last whole days or, while it is made, the one from
// before, or nil if there is none yet.
func (u *UnverifiableCounts) Get(ctx context.Context, db *gorm.DB, now time.Time) (*UnverifiableCount, error) {
	u.mu.Lock()
	last, counting := u.last, u.counting
	if last != nil && last.To.Equal(models.UTCDay(now)) {
		u.mu.Unlock()
		return last, nil
	}
	if counting == nil {
		if u.stopped {
			u.err, u.failedAt = context.Canceled, time.Now()
		}
		if u.err != nil && time.Since(u.failedAt) < countPause {
			defer u.mu.Unlock()
			if last != nil {
				return last, nil
			}
			return nil, u.err
		}
		counting = make(chan struct{})
		// Not the request's context: the next one needs the count too.
		ctx, cancel := context.WithTimeout(context.Background(), countTime)
		u.counting, u.cancel = counting, cancel
		db := dbhold.Unheld(db).WithContext(ctx)
		safe.Go("unverifiable calls", func() {
			defer cancel()
			u.count(db, now)
		})
	}
	u.mu.Unlock()
	if last != nil {
		return last, nil
	}
	select {
	case <-counting:
	case <-time.After(firstWait):
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.last, u.err
}

func (u *UnverifiableCounts) count(db *gorm.DB, now time.Time) {
	var c *UnverifiableCount
	err := errors.New("the calls could not be counted")
	defer func() { // also after a panic
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.err = err; err == nil {
			u.last = c
		} else {
			u.failedAt = time.Now()
			logger.Errorf("Count agent calls without a sign-in: %v", err)
		}
		close(u.counting)
		u.counting = nil
	}()
	if c, err = unverifiableCalls(db, now); err == nil {
		c.At = time.Now()
	}
}

// unverifiableCalls counts the agents' calls through the gateways with an App's
// key or an external token in the days that a pass looks at.
func unverifiableCalls(db *gorm.DB, now time.Time) (*UnverifiableCount, error) {
	to := models.UTCDay(now)
	out := &UnverifiableCount{From: to.AddDate(0, 0, -lookBack), To: to}
	type key struct{ credential, agentType string }
	all := map[key]*UnverifiableCalls{}
	for day := out.From; day.Before(to); day = day.AddDate(0, 0, 1) {
		var rows []UnverifiableCalls
		// The gateway's own calls to judge or classify one aren't the agent's.
		if err := db.Model(&models.LLMChatRecord{}).
			Select(credentialsSQL+" AS credential, agent_type_id AS agent_type, COUNT(*) AS calls").
			Where(models.TimeRange(db, "time_stamp", day, day.AddDate(0, 0, 1))).
			Where("agent_type_id <> '' AND credential_type IN ?", unverifiable).
			Where("COALESCE(interaction_type, '') NOT IN ?", []models.InteractionType{models.GuardrailJudgeInteraction, models.ContextClassifierInteraction}).
			Group(credentialsSQL + ", agent_type_id").Order("calls DESC, agent_type").Limit(maxTypesADay + 1).Scan(&rows).Error; err != nil {
			return nil, err
		}
		if len(rows) > maxTypesADay {
			rows, out.More = rows[:maxTypesADay], true
		}
		for _, r := range rows {
			k := key{r.Credential, models.DiscoveredAgentTypeID(r.AgentType)}
			if all[k] == nil {
				all[k] = &UnverifiableCalls{Credential: k.credential, AgentType: k.agentType}
			}
			all[k].Calls += r.Calls
			all[k].LastOn = day
		}
	}
	for _, c := range all {
		out.Calls = append(out.Calls, *c)
	}
	slices.SortFunc(out.Calls, func(a, b UnverifiableCalls) int {
		return cmp.Or(cmp.Compare(b.Calls, a.Calls), cmp.Compare(a.AgentType, b.AgentType), cmp.Compare(a.Credential, b.Credential))
	})
	if len(out.Calls) > maxCalls {
		out.Calls, out.More = out.Calls[:maxCalls], true
	}
	return out, nil
}
