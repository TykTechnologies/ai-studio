package spendanomaly

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// reopenWithin: a breach within this long of a resolve reopens the resolved
// anomaly (with cost.anomaly.escalated) instead of opening a new one (EC-21).
const reopenWithin = 24 * time.Hour

// escalateFactor: an open anomaly escalates when a breach's excess reaches
// this multiple of the excess last alerted on.
const escalateFactor = 2.0

// resolveAfterInBand is the number of consecutive in-band windows that
// resolve an open anomaly (back_in_band).
const resolveAfterInBand = 3

var openStatuses = []string{models.SpendAnomalyStatusOpen, models.SpendAnomalyStatusAcknowledged}

// Store is the lifecycle of spend anomalies (DESIGN "Lifecycle state
// machine"): it applies runs, administrator actions, mutes, scope removals
// and edition changes to spend_anomalies, and writes each resulting event to
// spend_anomaly_outbox in the same transaction. The outbox publisher
// (Outbox) puts the events on the bus.
type Store struct {
	db  *gorm.DB
	now Clock
	// siteURL returns SITE_URL for the event's url (default from config).
	siteURL func() string
	// edition is the build's edition, carried in every event.
	edition Edition
	// written receives a non-blocking signal after a commit that wrote
	// outbox rows, so the publisher does not wait for its poll.
	written chan struct{}
}

var _ Lifecycle = (*Store)(nil)

// NewStore returns the lifecycle store on db.
func NewStore(db *gorm.DB) *Store {
	edition := EditionCommunity
	if config.IsEnterprise() {
		edition = EditionEnterprise
	}
	return &Store{
		db:      db,
		now:     time.Now,
		siteURL: func() string { return config.Get("").SiteURL },
		edition: edition,
		written: make(chan struct{}, 1),
	}
}

// Written is signalled after a commit that wrote outbox rows.
func (s *Store) Written() <-chan struct{} { return s.written }

// tx runs fn in one transaction and signals Written when it committed
// events.
func (s *Store) tx(ctx context.Context, fn func(w *writer) error) error {
	var events int
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		w := &writer{s: s, tx: tx}
		if err := fn(w); err != nil {
			return err
		}
		events = w.events
		return nil
	})
	if err == nil && events > 0 {
		select {
		case s.written <- struct{}{}:
		default:
		}
	}
	return err
}

// writer is one transaction of the store.
type writer struct {
	s      *Store
	tx     *gorm.DB
	events int
}

// locked starts a query that row-locks the rows it reads until the
// transaction ends (SELECT ... FOR UPDATE). Every read of an anomaly or of
// the watermark row that the transaction may change goes through it: the
// scheduler, the admin actions, the deletion subscriber and the sweeps write
// the same rows from different replicas, and a plain read would let a later
// save overwrite an earlier commit. On Postgres a waiting reader gets the committed row and skips it
// when it no longer matches (a resolved anomaly is not open); SQLite
// ignores the clause because its writers are serialised (_txlock=immediate).
func (w *writer) locked() *gorm.DB {
	return w.tx.Clauses(clause.Locking{Strength: "UPDATE"})
}

// Apply commits a run (Lifecycle): per scope and currency it opens,
// reopens, escalates or updates anomalies for the candidates, counts the
// in-band windows towards resolving them, writes anomalous windows to the
// exclusions, and advances the run's watermark, all in one transaction.
//
// An open anomaly is updated only by candidates and in-band windows of its
// own granularity and metric; an early signal of the open day is a day
// window. A breach of another granularity while an anomaly is open is the
// same incident and raises nothing (one open anomaly per scope and
// currency).
func (s *Store) Apply(ctx context.Context, run RunResult) error {
	at := run.At
	if at.IsZero() {
		at = s.now()
	}
	at = at.UTC()
	if err := checkCandidates(run.Candidates); err != nil {
		return err
	}
	return s.tx(ctx, func(w *writer) error {
		if err := w.lockOpen(runKeys(run)); err != nil {
			return err
		}
		for _, c := range run.Candidates {
			if err := w.applyCandidate(c, at); err != nil {
				return err
			}
		}
		// After the candidates, so an anomaly opened by this run is found.
		for _, r := range run.Related {
			if err := w.relate(r); err != nil {
				return err
			}
		}
		// Early signal runs judge a day in progress: being on track is not
		// a window back in band.
		if run.Kind != RunEarlySignal && len(run.InBand) > 0 {
			open, err := w.openAnomaliesFor(inBandKeys(run.InBand))
			if err != nil {
				return err
			}
			for _, ib := range run.InBand {
				a := open[openKey{scope: ib.Scope.Key(), currency: ib.Currency}]
				if err := w.applyInBand(run.Kind, a, ib, at); err != nil {
					return err
				}
			}
		}
		return w.advanceWatermark(run, at)
	})
}

// relate adds r.Related to the open or acknowledged anomaly of r.Scope in
// r.Currency, once; without one it does nothing. It emits no event.
func (w *writer) relate(r Relation) error {
	a, err := w.openAnomaly(r.Scope, r.Currency)
	if err != nil || a == nil {
		return err
	}
	merged := unionRelated(a.RelatedScopes, []RelatedScope{r.Related})
	if len(merged) == len(a.RelatedScopes) {
		return nil
	}
	a.RelatedScopes = merged
	return w.save(a)
}

// unionRelated appends the scopes of add not already in have (by type and
// id).
func unionRelated(have, add []RelatedScope) []RelatedScope {
	out := append([]RelatedScope{}, have...)
	for _, r := range add {
		if !slices.ContainsFunc(out, func(h RelatedScope) bool { return h.Type == r.Type && h.ID == r.ID }) {
			out = append(out, r)
		}
	}
	return out
}

// ErrDuplicateCandidate is returned for a run with more than one candidate
// per CandidateKey; the evaluator keeps one (MetricPrecedes).
var ErrDuplicateCandidate = errors.New("spend anomaly run: more than one candidate for a scope, currency and window")

// checkCandidates refuses a run with two candidates for one CandidateKey,
// before anything is written.
func checkCandidates(cands []Candidate) error {
	seen := make(map[CandidateKey]bool, len(cands))
	for _, c := range cands {
		k := c.Key()
		if seen[k] {
			return fmt.Errorf("%w: %s %d %s %s %s", ErrDuplicateCandidate,
				k.Scope.Type, k.Scope.ID, k.Currency, k.Granularity, k.WindowStart.Format(time.RFC3339))
		}
		seen[k] = true
	}
	return nil
}

// openAnomaly loads the scope's open or acknowledged anomaly in a currency.
func (w *writer) openAnomaly(scope Key, currency string) (*models.SpendAnomaly, error) {
	var a models.SpendAnomaly
	err := w.locked().Where("scope_type = ? AND scope_id = ? AND currency = ? AND status IN ?",
		string(scope.Type), scope.ID, currency, openStatuses).Take(&a).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load open spend anomaly: %w", err)
	}
	return &a, nil
}

func (w *writer) applyCandidate(c Candidate, at time.Time) error {
	if c.Type != TypeEarlySignal && c.Type != TypeNewSpender {
		if err := w.exclude(c.Scope.Key(), c.Window, models.SpendExclusionAnomalous); err != nil {
			return err
		}
	}
	open, err := w.openAnomaly(c.Scope.Key(), c.Currency)
	if err != nil {
		return err
	}
	if open != nil {
		return w.breachOpen(open, c, at)
	}

	// The same window was already recorded: marked expected by an
	// administrator (an early signal of the day, again), or resolved.
	var same models.SpendAnomaly
	err = w.locked().Where("scope_type = ? AND scope_id = ? AND granularity = ? AND window_start = ? AND currency = ?",
		string(c.Scope.Type), c.Scope.ID, string(c.Window.Granularity), c.Window.Start, c.Currency).Take(&same).Error
	switch {
	case err == nil && same.Status == models.SpendAnomalyStatusExpected:
		return nil
	case err == nil:
		return w.reopen(&same, c, at)
	case !errors.Is(err, gorm.ErrRecordNotFound):
		return fmt.Errorf("load spend anomaly window: %w", err)
	}

	var recent models.SpendAnomaly
	err = w.locked().Where("scope_type = ? AND scope_id = ? AND currency = ? AND status = ? AND resolved_at >= ?",
		string(c.Scope.Type), c.Scope.ID, c.Currency, models.SpendAnomalyStatusResolved, at.Add(-reopenWithin)).
		Order("resolved_at DESC").Take(&recent).Error
	switch {
	case err == nil:
		return w.reopen(&recent, c, at)
	case !errors.Is(err, gorm.ErrRecordNotFound):
		return fmt.Errorf("load recently resolved spend anomaly: %w", err)
	}

	a := models.SpendAnomaly{
		Status:            models.SpendAnomalyStatusOpen,
		OpenedAt:          at,
		LastAlertedExcess: c.Verdict.Excess,
	}
	setWindow(&a, c)
	setNumbers(&a, c, at)
	if err := w.tx.Create(&a).Error; err != nil {
		return fmt.Errorf("create spend anomaly: %w", err)
	}
	return w.emit(&a, TopicOpened, nil, at)
}

// reopen turns a resolved anomaly back into an open one for a new breach
// (EC-21).
func (w *writer) reopen(a *models.SpendAnomaly, c Candidate, at time.Time) error {
	a.Status = models.SpendAnomalyStatusOpen
	a.ResolveReason = ""
	a.ResolvedAt = nil
	a.InBandCount = 0
	a.LastAlertedExcess = c.Verdict.Excess
	a.ActorID, a.ActionReason = 0, ""
	// A new window's contributors and related scopes, as the candidate
	// carries them: nothing of the resolved window's is kept.
	a.Contributors, a.RelatedScopes = nil, nil
	setWindow(a, c)
	setNumbers(a, c, at)
	if err := w.save(a); err != nil {
		return err
	}
	return w.emit(a, TopicEscalated, nil, at)
}

// breachOpen applies a breach to the scope's open anomaly.
func (w *writer) breachOpen(a *models.SpendAnomaly, c Candidate, at time.Time) error {
	// An early signal confirmed by its completed day becomes the daily
	// anomaly, silently (EC-22).
	if a.Type == models.SpendAnomalyTypeEarlySignal && c.Type == TypeDaily && a.WindowStart.Equal(c.Window.Start) {
		a.Type = models.SpendAnomalyTypeDaily
		a.InBandCount = 0
		setNumbers(a, c, at)
		return w.save(a)
	}
	if a.Granularity != string(c.Window.Granularity) || a.Metric != string(c.Metric) {
		a.LastEvaluatedAt = at
		return w.save(a)
	}
	a.InBandCount = 0
	setNumbers(a, c, at)
	if c.Verdict.Excess >= escalateFactor*a.LastAlertedExcess {
		a.LastAlertedExcess = c.Verdict.Excess
		if err := w.save(a); err != nil {
			return err
		}
		return w.emit(a, TopicEscalated, nil, at)
	}
	return w.save(a)
}

// applyInBand counts an in-band window towards resolving the scope's open
// anomaly of the same granularity and metric.
// openKey identifies the one open anomaly of a scope in a currency.
type openKey struct {
	scope    Key
	currency string
}

// lockKeyChunk bounds the keys (three parameters each) and ids per query.
const lockKeyChunk = 1000

// runKeys returns the scopes and currencies whose open anomaly a run may
// change: its candidates', relations' and in-band windows'.
func runKeys(run RunResult) []openKey {
	keys := make([]openKey, 0, len(run.Candidates)+len(run.Related)+len(run.InBand))
	for _, c := range run.Candidates {
		keys = append(keys, openKey{scope: c.Scope.Key(), currency: c.Currency})
	}
	for _, r := range run.Related {
		keys = append(keys, openKey{scope: r.Scope, currency: r.Currency})
	}
	if run.Kind != RunEarlySignal {
		keys = append(keys, inBandKeys(run.InBand)...)
	}
	return keys
}

func inBandKeys(inBand []InBand) []openKey {
	keys := make([]openKey, len(inBand))
	for i, ib := range inBand {
		keys[i] = openKey{scope: ib.Scope.Key(), currency: ib.Currency}
	}
	return keys
}

// openRows queries the open and acknowledged anomalies of keys, a chunk of
// keys at a time, through q (locked or not) and passes each chunk's rows to
// add.
func (w *writer) openRows(keys []openKey, q func() *gorm.DB, add func([]models.SpendAnomaly)) error {
	seen := map[openKey]bool{}
	var tuples [][]any
	for _, k := range keys {
		if !seen[k] {
			seen[k] = true
			tuples = append(tuples, []any{string(k.scope.Type), k.scope.ID, k.currency})
		}
	}
	for start := 0; start < len(tuples); start += lockKeyChunk {
		var rows []models.SpendAnomaly
		if err := q().Where("(scope_type, scope_id, currency) IN ? AND status IN ?",
			tuples[start:min(start+lockKeyChunk, len(tuples))], openStatuses).
			Order("id").Find(&rows).Error; err != nil {
			return fmt.Errorf("load open spend anomalies: %w", err)
		}
		add(rows)
	}
	return nil
}

// lockOpen row-locks the open and acknowledged anomalies of keys before the
// run changes any of them, all in ascending id order: the sweeps, the
// deletion subscriber and the mute resolver lock several anomalies in id
// order too, and locks taken in another order could deadlock with them.
// The ids are found first and then locked in ascending chunks, so the order
// holds across chunks. Locks taken later in the transaction are on rows it
// already holds, rows it created, or resolved and expected rows the others
// do not lock.
func (w *writer) lockOpen(keys []openKey) error {
	var ids []uint
	if err := w.openRows(keys, func() *gorm.DB { return w.tx.Select("id") }, func(rows []models.SpendAnomaly) {
		for _, a := range rows {
			ids = append(ids, a.ID)
		}
	}); err != nil {
		return err
	}
	slices.Sort(ids)
	for start := 0; start < len(ids); start += lockKeyChunk {
		var locked []models.SpendAnomaly
		if err := w.locked().Select("id").Where("id IN ?", ids[start:min(start+lockKeyChunk, len(ids))]).
			Order("id").Find(&locked).Error; err != nil {
			return fmt.Errorf("lock open spend anomalies: %w", err)
		}
	}
	return nil
}

// openAnomaliesFor loads the open and acknowledged anomalies of keys by
// scope and currency, in one query per chunk of keys rather than one per
// in-band window. lockOpen already holds them (or the run created them),
// so the lock it takes waits for nothing.
func (w *writer) openAnomaliesFor(keys []openKey) (map[openKey]*models.SpendAnomaly, error) {
	open := map[openKey]*models.SpendAnomaly{}
	err := w.openRows(keys, w.locked, func(rows []models.SpendAnomaly) {
		for i := range rows {
			a := &rows[i]
			open[openKey{scope: Key{Type: ScopeType(a.ScopeType), ID: a.ScopeID}, currency: a.Currency}] = a
		}
	})
	return open, err
}

// applyInBand counts an in-band window towards resolving a, the open
// anomaly of the window's scope and currency (nil when there is none).
func (w *writer) applyInBand(kind RunKind, a *models.SpendAnomaly, ib InBand, at time.Time) error {
	// An anomaly closed by an earlier window of this run stays in the map.
	if a == nil || !slices.Contains(openStatuses, a.Status) {
		return nil
	}
	if a.Granularity != string(ib.Window.Granularity) || a.Metric != string(ib.Metric) {
		return nil
	}
	a.LastEvaluatedAt = at
	if a.Type == models.SpendAnomalyTypeEarlySignal && kind == RunDaily && a.WindowStart.Equal(ib.Window.Start) {
		return w.resolve(a, ResolveProjectionNotMet, nil, at)
	}
	a.InBandCount++
	if a.InBandCount >= resolveAfterInBand && !ib.Held {
		return w.resolve(a, ResolveBackInBand, nil, at)
	}
	return w.save(a)
}

// resolve resolves an anomaly and emits cost.anomaly.resolved.
func (w *writer) resolve(a *models.SpendAnomaly, reason ResolveReason, change *EventChange, at time.Time) error {
	a.Status = models.SpendAnomalyStatusResolved
	a.ResolveReason = string(reason)
	a.ResolvedAt = &at
	if err := w.save(a); err != nil {
		return err
	}
	return w.emit(a, TopicResolved, change, at)
}

func (w *writer) save(a *models.SpendAnomaly) error {
	if err := w.tx.Save(a).Error; err != nil {
		return fmt.Errorf("save spend anomaly %d: %w", a.ID, err)
	}
	return nil
}

// exclude keeps a window out of later baselines. An expected mark wins over
// anomalous.
func (w *writer) exclude(scope Key, win Window, reason string) error {
	ex := models.SpendAnomalyExclusion{
		ScopeType:   string(scope.Type),
		ScopeID:     scope.ID,
		Granularity: string(win.Granularity),
		WindowStart: win.Start,
		Reason:      reason,
	}
	onConflict := clause.OnConflict{DoNothing: true}
	if reason == models.SpendExclusionExpected {
		onConflict = clause.OnConflict{
			Columns: []clause.Column{
				{Name: "scope_type"}, {Name: "scope_id"}, {Name: "granularity"}, {Name: "window_start"},
			},
			DoUpdates: clause.AssignmentColumns([]string{"reason"}),
		}
	}
	if err := w.tx.Clauses(onConflict).Create(&ex).Error; err != nil {
		return fmt.Errorf("write spend anomaly exclusion: %w", err)
	}
	return nil
}

// advanceWatermark records the run as evaluated: the hour or day window
// start, or the early signal's instant. A watermark never moves back.
func (w *writer) advanceWatermark(run RunResult, at time.Time) error {
	st := models.SpendAnomalyState{ID: models.SpendAnomalyStateID}
	if err := w.tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&st).Error; err != nil {
		return fmt.Errorf("create spend anomaly state: %w", err)
	}
	if err := w.locked().Take(&st, models.SpendAnomalyStateID).Error; err != nil {
		return fmt.Errorf("load spend anomaly state: %w", err)
	}
	var col string
	var mark time.Time
	var cur *time.Time
	switch run.Kind {
	case RunHourly:
		col, mark, cur = "hour_watermark", run.Window.Start, st.HourWatermark
	case RunDaily:
		col, mark, cur = "day_watermark", run.Window.Start, st.DayWatermark
	case RunEarlySignal:
		col, mark, cur = "last_early_signal_at", at, st.LastEarlySignalAt
	default:
		return fmt.Errorf("spend anomaly run: unknown kind %q", run.Kind)
	}
	if cur != nil && !mark.After(*cur) {
		return nil
	}
	if err := w.tx.Model(&st).Update(col, mark.UTC()).Error; err != nil {
		return fmt.Errorf("advance spend anomaly %s: %w", col, err)
	}
	return nil
}

// setWindow sets what a new or reopened anomaly is about.
func setWindow(a *models.SpendAnomaly, c Candidate) {
	a.ScopeType = string(c.Scope.Type)
	a.ScopeID = c.Scope.ID
	a.Currency = c.Currency
	a.Type = string(c.Type)
	a.Granularity = string(c.Window.Granularity)
	a.WindowStart = c.Window.Start.UTC()
	a.WindowEnd = c.Window.End.UTC()
}

// setNumbers copies a candidate's evaluation onto an anomaly. Contributors,
// budget and the scope snapshots are kept when the candidate does not carry
// them; an empty contributors list ("not computed", past the cap) keeps the
// stored ones too. Related scopes are merged: a later breach does not drop a
// parent listed earlier. A reopen clears both first (reopen).
func setNumbers(a *models.SpendAnomaly, c Candidate, at time.Time) {
	v := c.Verdict
	a.Metric = string(c.Metric)
	a.Unpriced = c.Unpriced
	a.Severity = string(v.Severity)
	a.Confidence = string(v.Confidence)
	a.Expected = v.Expected
	a.BandUpper = v.BandUpper
	a.Floor = v.Floor
	a.Actual = v.Actual
	a.Projected = v.Projected
	a.Excess = v.Excess
	a.DeviationPct = nil
	if !v.NewActivity {
		d := v.DeviationPct
		a.DeviationPct = &d
	}
	a.Driver = string(v.Driver)
	// An empty list is "not computed" (a mass event past the contributor
	// cap), not "none": it never replaces contributors already stored.
	if len(c.Contributors) > 0 || c.Contributors != nil && a.Contributors == nil {
		a.Contributors = c.Contributors
	}
	if c.RelatedScopes != nil {
		a.RelatedScopes = unionRelated(a.RelatedScopes, c.RelatedScopes)
	}
	if c.Budget != nil {
		a.Budget = c.Budget
	}
	if c.Scope.Name != "" {
		a.ScopeName = c.Scope.Name
	}
	if c.Scope.ExternalID != "" {
		a.ScopeExternalID = c.Scope.ExternalID
	}
	a.LastEvaluatedAt = at
}
