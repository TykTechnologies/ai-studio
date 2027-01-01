// Package bypassfindings compares what the vendors of coding agents report, and
// what the gateways saw, once a day (Enterprise, TAS-112). It opens a finding for
// each user or key that seems to use an agent around the gateway or its policy.
//
// No finding is no proof: a client can hide what it is from its vendor, and a user
// who has a call through a gateway on a day is not a finding of that day.
package bypassfindings

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentgovernance"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/partition"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/services/governanceoutbox"
	"github.com/TykTechnologies/midsommar/v2/services/vendorusage"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

const (
	// Page is the findings' page in the admin UI.
	Page = "/admin/bypass-findings"

	// lookBack is how many whole UTC days a pass looks at. Vendors take up to
	// some days to report one.
	lookBack = 7
	// quietDays is after how many days without it an acknowledged finding opens
	// again if it comes back.
	quietDays = 30

	interval  = time.Hour // between looks whether a pass is due
	stopWait  = 10 * time.Second
	maxDetail = 255 // BypassFinding.Detail
)

// Start looks for findings on the leading replica until stop, once each UTC day and
// when a replica starts to lead, and an hour later if that failed. In Community
// Edition it does nothing. stop has to be called before the lease is released.
func Start(db *gorm.DB, leader partition.Leader) (stop func()) {
	if !config.IsEnterprise() {
		return func() {}
	}
	f := &finder{db: dbhold.Unheld(db), now: time.Now, siteURL: config.Get("").SiteURL}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		safe.Loop("bypass findings", ctx.Done(), func() {
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				if err := f.daily(ctx, leader.IsLeader); err != nil && ctx.Err() == nil {
					logger.Errorf("Bypass findings: %v", err)
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(stopWait):
			logger.Warnf("Bypass findings: stopping timed out")
		}
	}
}

type finder struct {
	db      *gorm.DB
	now     func() time.Time
	siteURL string
	passed  time.Time // the UTC day of the last pass that didn't fail
}

// daily makes the day's pass if this replica leads and it isn't done.
func (f *finder) daily(ctx context.Context, leads func() bool) error {
	today := models.UTCDay(f.now())
	if !leads() || f.passed.Equal(today) {
		return nil
	}
	if err := f.pass(ctx, leads); err != nil {
		return err
	}
	if leads() {
		f.passed = today
	}
	return nil
}

// pass looks at the last whole days. Those it looked at before change nothing
// again. A source that fails doesn't stop the other one.
func (f *finder) pass(ctx context.Context, leads func() bool) error {
	db := f.db.WithContext(ctx)
	to := models.UTCDay(f.now())
	from := to.AddDate(0, 0, -lookBack)
	var failed []error
	// A user can be deleted while a pass stores a finding about them.
	users := db.Model(&models.User{}).Select("id")
	if err := db.Where("user_id <> 0 AND user_id NOT IN (?)", users).Delete(&models.BypassFinding{}).Error; err != nil {
		failed = append(failed, fmt.Errorf("delete the findings of deleted users: %w", err))
	}
	for name, source := range map[string]func(sightings, *gorm.DB, time.Time, time.Time) error{
		"vendors' usage": sightings.atVendors, "gateways' calls": sightings.onGateway,
	} {
		seen := sightings{}
		if err := source(seen, db, from, to); err != nil {
			failed = append(failed, fmt.Errorf("read the %s: %w", name, err))
			continue
		}
		for _, s := range seen.sorted() {
			if !leads() {
				return nil
			}
			if err := f.store(db, s); err != nil {
				failed = append(failed, fmt.Errorf("store a finding: %w", err))
				break
			}
		}
	}
	return errors.Join(failed...)
}

// store opens the finding of s, or adds s to it. An acknowledged one opens again
// if there is something new.
func (f *finder) store(db *gorm.DB, s *sighting) error {
	now := f.now().UTC()
	return db.Transaction(func(tx *gorm.DB) error {
		row := models.BypassFinding{Type: s.Type, Vendor: s.Vendor, Actor: s.Actor, AgentType: s.AgentType, UserID: s.UserID,
			Detail: joinDetails("", s.Details), Status: models.BypassOpen, FirstSeenAt: s.First, LastSeenAt: s.Last}
		key := clause.OnConflict{Columns: []clause.Column{{Name: "type"}, {Name: "vendor"}, {Name: "actor"}, {Name: "agent_type"}},
			TargetWhere: clause.Where{Exprs: []clause.Expression{gorm.Expr("actor <> ''")}}, DoNothing: true}
		same := tx.Where("type = ? AND vendor = ? AND actor = ? AND agent_type = ?", s.Type, s.Vendor, s.Actor, s.AgentType)
		if s.Actor == "" {
			key.Columns = []clause.Column{{Name: "type"}, {Name: "vendor"}, {Name: "agent_type"}, {Name: "user_id"}}
			key.TargetWhere = clause.Where{Exprs: []clause.Expression{gorm.Expr("actor = ''")}}
			same = same.Where("user_id = ?", s.UserID)
		}
		created := tx.Clauses(key).Create(&row)
		if created.Error != nil {
			return created.Error
		}
		if created.RowsAffected > 0 {
			return f.opened(tx, row, now)
		}
		var old models.BypassFinding
		if err := same.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&old).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil // deleted meanwhile with its user; the next pass sees to it
			}
			return err
		}
		if old.Status == models.BypassGateway {
			return nil
		}
		next, reopened, err := merge(tx, old, s)
		if err != nil {
			return err
		}
		if next == old {
			return nil
		}
		if err := tx.Select("user_id", "detail", "status", "first_seen_at", "last_seen_at", "acknowledged_by", "acknowledged_at").Save(&next).Error; err != nil {
			return err
		}
		if reopened {
			return f.opened(tx, next, now)
		}
		return nil
	})
}

// merge adds s to a finding, and reports whether that opens it.
func merge(tx *gorm.DB, old models.BypassFinding, s *sighting) (next models.BypassFinding, reopened bool, err error) {
	next = old
	next.Detail = joinDetails(old.Detail, s.Details)
	if s.Last.After(old.LastSeenAt) {
		next.LastSeenAt = s.Last
	}
	if s.UserID != old.UserID {
		// It is someone else's now, and an acknowledgement was for the one before:
		// their finding starts with their use. One that was nobody's can have been
		// theirs all along, if it doesn't start in the time of a deleted account.
		other := old.UserID != 0
		if !other && s.First.After(old.FirstSeenAt) {
			people, err := vendorusage.LoadPeople(tx, s.Vendor, []string{s.Actor})
			if err != nil {
				return old, false, err
			}
			other = people.UserID(s.Actor, old.FirstSeenAt) != s.UserID
		}
		if next.UserID = s.UserID; other {
			next.FirstSeenAt, next.Detail = s.First, joinDetails("", s.Details)
			next.Status, next.AcknowledgedBy, next.AcknowledgedAt = models.BypassOpen, 0, nil
			return next, true, nil
		}
	}
	if old.Status != models.BypassAcknowledged {
		return next, false, nil
	}
	isNew := s.First.After(old.LastSeenAt.AddDate(0, 0, quietDays))
	switch s.Type {
	case models.BypassUnknownKey:
		isNew = false // the key is known now
	case models.BypassUnverifiedPolicy:
		isNew = isNew || next.Detail != old.Detail // another policy pack, which no client chooses
	}
	if isNew {
		next.Status, next.AcknowledgedBy, next.AcknowledgedAt = models.BypassOpen, 0, nil
	}
	return next, isNew, nil
}

// joinDetails adds those that aren't there yet and fit. Those that are there stay,
// so the same calls never change it a second time.
func joinDetails(old string, more []string) string {
	var all []string
	if old != "" {
		all = strings.Split(old, ", ")
	}
	size := utf8.RuneCountInString(old)
	for _, d := range more {
		if d = strings.ReplaceAll(d, ", ", " "); d == "" || slices.Contains(all, d) {
			continue
		}
		n := utf8.RuneCountInString(d)
		if len(all) > 0 {
			n += len(", ")
		}
		if size+n <= maxDetail {
			all, size = append(all, d), size+n
		}
	}
	return strings.Join(all, ", ")
}

// opened writes the event of a finding that was opened, which names the user by id
// and not the vendor's address or key.
func (f *finder) opened(tx *gorm.DB, row models.BypassFinding, now time.Time) error {
	ev := agentgovernance.BypassFindingV1{SchemaVersion: agentgovernance.SchemaVersion, Topic: agentgovernance.TopicBypassFindingOpened, OccurredAt: now,
		FindingID: row.ID, Type: string(row.Type), Vendor: row.Vendor, AgentType: row.AgentType, UserID: row.UserID,
		FirstSeenAt: row.FirstSeenAt.UTC(), LastSeenAt: row.LastSeenAt.UTC()}
	if f.siteURL != "" {
		ev.URL = strings.TrimRight(f.siteURL, "/") + Link(row.ID)
	}
	return governanceoutbox.Add(tx, ev.Topic, row.ID, now, func(id string) any {
		ev.EventID = id
		return ev
	})
}

// Link is the in-app path of a finding.
func Link(id uint) string { return Page + "?id=" + strconv.FormatUint(uint64(id), 10) }

// ErrStatus refuses a status that a finding can't have.
var ErrStatus = errors.New("the status must be open, acknowledged, or gateway for a user or key of a vendor")

// SetStatus acknowledges a finding, opens it again, or says that its actor is the
// gateway's own at the vendor. It returns the finding before and after.
func SetStatus(db *gorm.DB, id uint, status string, by uint, now time.Time) (before, after models.BypassFinding, err error) {
	if !slices.Contains([]string{models.BypassOpen, models.BypassAcknowledged, models.BypassGateway}, status) {
		return before, after, ErrStatus
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&before, id).Error; err != nil {
			return err
		}
		if after = before; before.Status == status {
			return nil
		}
		if status == models.BypassGateway && before.Actor == "" {
			return ErrStatus
		}
		now = now.UTC()
		after.Status, after.AcknowledgedBy, after.AcknowledgedAt = status, by, &now
		if status == models.BypassOpen {
			after.AcknowledgedBy, after.AcknowledgedAt = 0, nil
		}
		return tx.Select("status", "acknowledged_by", "acknowledged_at").Save(&after).Error
	})
	return before, after, err
}
