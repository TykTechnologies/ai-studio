package vendorusage

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/partition"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

const (
	// passInterval is how often the connectors are looked at.
	passInterval = time.Minute
	// retryAfterRun is how long a connector rests after a run that failed, or
	// that did not get to yesterday. It is longer than runTimeout, so that no
	// other replica starts a run beside one that is still going.
	retryAfterRun = time.Hour
	runTimeout    = 30 * time.Minute
	stopWait      = 10 * time.Second
	// historyDays is how much of the time before a connector it reads.
	historyDays = 30
	insertBatch = 500
)

var (
	errChanged = errors.New("the connector was changed meanwhile")
	errStopped = errors.New("this replica no longer leads")
)

// StartImport runs the connectors on the leading replica until stop. In Community
// Edition it does nothing. stop has to be called before the lease is released.
func StartImport(db *gorm.DB, leader partition.Leader) (stop func()) {
	if !config.IsEnterprise() {
		return func() {}
	}
	i := &importer{db: dbhold.Unheld(db), leader: leader, now: time.Now, vendor: vendorByID}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		safe.Loop("vendor usage import", ctx.Done(), func() {
			ticker := time.NewTicker(passInterval)
			defer ticker.Stop()
			for {
				i.pass(ctx)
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
			logger.Warnf("Vendor usage: stopping the import timed out")
		}
	}
}

type importer struct {
	db     *gorm.DB
	leader partition.Leader
	now    func() time.Time
	vendor func(id string) (Vendor, bool)
}

// pass runs the connectors that are due, one after another.
func (i *importer) pass(ctx context.Context) {
	if !i.leader.IsLeader() {
		return
	}
	connectors, err := List(i.db.WithContext(ctx).Where("paused = ?", false))
	if err != nil {
		if ctx.Err() == nil {
			logger.Errorf("Vendor usage: the connectors could not be read: %v", err)
		}
		return
	}
	for _, c := range connectors {
		if ctx.Err() != nil || !i.leader.IsLeader() {
			return
		}
		claimed, err := i.claim(ctx, c)
		if err != nil {
			logger.Errorf("Vendor usage: connector %d could not be started: %v", c.ID, err)
		}
		if claimed {
			i.run(ctx, c)
		}
	}
}

// claim takes a connector that is due, for one replica only. One is due on every
// new UTC day, and an hour after a run that has to be repeated.
func (i *importer) claim(ctx context.Context, c models.VendorConnector) (bool, error) {
	now := i.now().UTC()
	before := dayOf(now)
	if again := now.Add(-retryAfterRun); again.After(before) && (c.LastError != "" || c.ImportedThrough == nil || dayOf(*c.ImportedThrough).Before(before.AddDate(0, 0, -1))) {
		before = again
	}
	if c.LastRunAt != nil && !c.LastRunAt.Before(before) {
		return false, nil
	}
	res := i.db.WithContext(ctx).Model(&models.VendorConnector{}).
		Where("id = ? AND paused = ? AND (last_run_at IS NULL OR last_run_at < ?)", c.ID, false, before).
		UpdateColumn("last_run_at", now)
	return res.RowsAffected == 1, res.Error
}

// run imports what is missing, and once a day what can have changed.
func (i *importer) run(ctx context.Context, c models.VendorConnector) {
	timed, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	err := i.importDays(timed, &c)
	if errors.Is(err, errChanged) || errors.Is(err, errStopped) || ctx.Err() != nil {
		return
	}
	text := ""
	if err != nil {
		if timed.Err() != nil {
			err = errors.New("the run took too long. The next one carries on from there")
		}
		text = err.Error()
		logger.Warnf("Vendor usage: connector %d (%s): %s", c.ID, c.Vendor, text)
	}
	// The error of an old key is not one of the new.
	if err := i.db.WithContext(ctx).Model(&models.VendorConnector{}).Where("id = ? AND api_key_encrypted = ?", c.ID, c.APIKeyEncrypted).
		UpdateColumn("last_error", text).Error; err != nil {
		logger.Errorf("Vendor usage: the result of connector %d could not be stored: %v", c.ID, err)
	}
}

func (i *importer) importDays(ctx context.Context, c *models.VendorConnector) error {
	v, ok := i.vendor(c.Vendor)
	if !ok {
		return errUnknownVendor
	}
	a, err := v.account(c)
	if err != nil {
		return err
	}
	today := dayOf(i.now())
	first := dayOf(c.CreatedAt).AddDate(0, 0, -historyDays)
	if oldest := v.Oldest(today); first.Before(oldest) {
		first = oldest
	}
	next := first
	if c.ImportedThrough != nil {
		if after := dayOf(*c.ImportedThrough).AddDate(0, 0, 1); after.After(next) {
			next = after
		}
	}
	// What is new comes first.
	for day := next; day.Before(today); day = day.AddDate(0, 0, 1) {
		early := i.now().Before(day.AddDate(0, 0, 1).Add(v.Delay))
		if early && v.Unsaid {
			break
		}
		err := i.importDay(ctx, v, a, c, day, true)
		if waits := errors.Is(err, ErrNotReady) || errors.Is(err, ErrNoData); waits && early {
			break // as it says
		}
		if err != nil {
			return err
		}
	}
	if c.LastError == "" && c.LastRunAt != nil && !dayOf(*c.LastRunAt).Before(today) {
		return nil // read again today already
	}
	from := v.Corrected(today)
	if from.Before(first) {
		from = first
	}
	for day := from; day.Before(next); day = day.AddDate(0, 0, 1) {
		if err := i.importDay(ctx, v, a, c, day, false); err != nil {
			return err
		}
	}
	return nil
}

// importDay replaces a day with what the vendor says now. If anything is wrong,
// what is stored stays.
func (i *importer) importDay(ctx context.Context, v Vendor, a *Account, c *models.VendorConnector, day time.Time, isNew bool) error {
	if !i.leader.IsLeader() {
		return errStopped
	}
	rows, err := v.Fetch(ctx, a, day)
	if errors.Is(err, ErrNoData) && day.Before(dayOf(c.CreatedAt)) {
		if !isNew {
			return nil
		}
		// From before the account, or longer ago than the vendor keeps. See Known.
		rows, err = nil, nil
	}
	if err == nil {
		err = check(rows)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", day.Format(time.DateOnly), err)
	}
	if !i.leader.IsLeader() {
		return errStopped
	}
	return i.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now, err := Get(tx.Clauses(clause.Locking{Strength: "UPDATE"}), c.ID)
		if errors.Is(err, gorm.ErrRecordNotFound) || err == nil && (now.Paused || now.APIKeyEncrypted != c.APIKeyEncrypted || !reflect.DeepEqual(now.Config, c.Config)) {
			return errChanged
		}
		if err != nil {
			return err
		}
		if v.Keep != nil && !isNew {
			var stored []models.VendorUsageDay
			if err := tx.Where("connector_id = ? AND day = ?", c.ID, day).Order("actor").Find(&stored).Error; err != nil {
				return err
			}
			rows = v.Keep(stored, rows)
			if err := check(rows); err != nil {
				return fmt.Errorf("%s: %w", day.Format(time.DateOnly), err)
			}
		}
		for n := range rows {
			rows[n].ID, rows[n].ConnectorID, rows[n].Vendor, rows[n].Day = 0, c.ID, c.Vendor, day
		}
		if err := tx.Where("connector_id = ? AND day = ?", c.ID, day).Delete(&models.VendorUsageDay{}).Error; err != nil {
			return err
		}
		if len(rows) > 0 {
			if err := tx.CreateInBatches(rows, insertBatch).Error; err != nil {
				return err
			}
		}
		if !isNew || now.ImportedThrough != nil && !dayOf(*now.ImportedThrough).Before(day) {
			return nil
		}
		return tx.Model(now).UpdateColumn("imported_through", day).Error
	})
}

// check is what holds for the rows of every vendor.
func check(rows []models.VendorUsageDay) error {
	seen := map[[4]string]bool{}
	for _, r := range rows {
		key := [4]string{r.Product, r.ActorType, r.Actor, r.Currency}
		switch {
		case seen[key]:
			return errors.New("the connector returned two rows for one actor")
		case r.Product == "" || r.ActorType == "" || r.Actor == "" && r.ActorType != models.VendorActorUnattributed:
			return errors.New("the connector returned a row without a product or an actor")
		case r.CostNanos != nil && r.Currency == "":
			return errors.New("the connector returned a cost without a currency")
		case r.Requests == nil && r.InputTokens == nil && r.OutputTokens == nil && r.CacheReadTokens == nil && r.CacheWriteTokens == nil && r.CostNanos == nil:
			return errors.New("the connector returned a row without a number")
		}
		seen[key] = true
	}
	return nil
}

// Known reports whether a day without rows was a day without use. It was not
// necessarily one before the connector was made, as a vendor can have nothing for
// it, and not after the last import.
func Known(c models.VendorConnector, day time.Time) bool {
	day = dayOf(day)
	return c.ImportedThrough != nil && !day.After(dayOf(*c.ImportedThrough)) && !day.Before(dayOf(c.CreatedAt))
}
