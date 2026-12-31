package ledger

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// What a session's context was made of and what it cost, for the API. Sessions
// and turns come from the rollups, calls and tool results from the raw rows, as
// long as the session has them all. Nothing here checks who asks.

// sessionReads is how many sessions are computed for the API at once: each can
// take about 100 MB (maxCalls).
var sessionReads = make(chan struct{}, 2)

// readWait is how long a request waits for its turn before it gets ErrBusy.
const readWait = 5 * time.Second

// ErrBusy is returned when other sessions are being computed. Trying again helps.
var ErrBusy = errors.New("too many sessions are being computed")

// Session is what is known of a session as a whole.
type Session struct {
	models.LedgerTotals
	Turns int64
	// StartedAt is zero without a rollup.
	StartedAt time.Time
	// RawExpiredOn is the day since when calls and tool results cannot be looked
	// at, nil while they can.
	RawExpiredOn *time.Time
	// UpdatedAt is when the rollup was computed, nil without one. Only Calls is
	// known then.
	UpdatedAt         *time.Time
	TaxonomyVersionID uint
}

func requestOf(key models.SessionKey) *models.LedgerRollRequest {
	return &models.LedgerRollRequest{AppID: key.AppID, UserID: key.UserID, SessionID: key.SessionID}
}

// ReadSession returns the breakdown of a session. It does not have the sessions
// this one started.
func ReadSession(ctx context.Context, db *gorm.DB, key models.SessionKey) (out Session, err error) {
	db = db.WithContext(ctx)
	stored, err := storedSession(db, requestOf(key))
	if err != nil {
		return out, err
	}
	if stored == nil {
		return out, requestOf(key).Records(db).Count(&out.Calls).Error
	}
	return Session{LedgerTotals: stored.LedgerTotals, Turns: stored.Turns, StartedAt: stored.StartedAt, RawExpiredOn: stored.RawExpiredOn,
		UpdatedAt: &stored.UpdatedAt, TaxonomyVersionID: stored.TaxonomyVersionID}, nil
}

// ReadTurns returns a page of the turns of a session, oldest first, and how many
// there are.
func ReadTurns(ctx context.Context, db *gorm.DB, key models.SessionKey, offset, limit int) (turns []models.LedgerTurnRollup, total int64, err error) {
	db = db.WithContext(ctx)
	if err := ofSession(db.Model(&models.LedgerTurnRollup{}), requestOf(key)).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	err = ofSession(db, requestOf(key)).Order("started_at, id").Offset(offset).Limit(limit).Find(&turns).Error
	return turns, total, err
}

// TurnsKeptFrom is the first day whose turns are kept.
func TurnsKeptFrom(now time.Time) time.Time {
	return now.UTC().Truncate(24*time.Hour).AddDate(0, 0, -turnDays)
}

// sessionLedger is the raw ledger of a session with what it takes to price it.
type sessionLedger struct {
	*ledger
	records []*models.LLMChatRecord
	price   listPrice
}

// readRaw calls fn with the raw ledger of a session. It does not when some of the
// rows are gone, and returns since when.
func readRaw(ctx context.Context, db *gorm.DB, key models.SessionKey, limit sizeLimit, fn func(sessionLedger)) (gone *time.Time, err error) {
	db = db.WithContext(ctx)
	expired := func() (*time.Time, error) {
		stored, err := storedSession(db, requestOf(key))
		if err != nil || stored == nil {
			return nil, err
		}
		return stored.RawExpiredOn, nil
	}
	if gone, err := expired(); err != nil || gone != nil {
		return gone, err
	}
	wait := time.NewTimer(readWait)
	defer wait.Stop()
	select {
	case sessionReads <- struct{}{}:
		defer func() { <-sessionReads }()
	case <-wait.C:
		return nil, ErrBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	rows, _, err := loadSession(db, requestOf(key), allTime, limit)
	if err != nil {
		return nil, err
	}
	// It is set before the first row goes, so without it all of them were read.
	if gone, err := expired(); err != nil || gone != nil {
		return gone, err
	}
	price, err := loadPrices(ctx, db)
	if err != nil {
		return nil, err
	}
	records := agentCalls(rows)
	fn(sessionLedger{newLedger(rows, records), records, price})
	return nil, nil
}

// Call is the breakdown of one call.
type Call struct {
	models.LedgerTotals // Calls is 1, CoveredCalls 1 or 0
	RawExpiredOn        *time.Time
	TaxonomyVersionID   uint
	// Classified is how the content of a usage row got its category. Nothing is
	// said of the categories for what was not classified.
	Classified map[CategoryTool][]Classification
}

// CategoryTool is what a usage row of a call is of.
type CategoryTool struct {
	CategoryID contextledger.CategoryID
	Tool       string
}

// Classification is a way in which content got its category. Content that an
// earlier call sent keeps the category, and the taxonomy version, it got then.
type Classification struct {
	Source            contextledger.Source
	TaxonomyVersionID uint
	// The lowest and the highest confidence of a model, nil when it is not known.
	MinConfidence, MaxConfidence *float32
}

// classified returns how the content of a call's usage rows was classified.
func (l *ledger) classified(c *call, usage []models.LedgerUsage) map[CategoryTool][]Classification {
	out := make(map[CategoryTool][]Classification, len(usage))
	for _, u := range usage {
		out[CategoryTool{u.CategoryID, u.Tool}] = nil
	}
	for _, b := range slices.Concat(l.blocksOf(c), c.output) {
		switch b.CategoryID {
		case contextledger.CategoryUnclassified, contextledger.CategoryPrivacy, contextledger.CategoryNotAttempted:
			continue
		}
		row := CategoryTool{b.CategoryID, l.kinds[b.kind].tool}
		if _, ok := out[row]; !ok {
			row.Tool = models.LedgerOtherTools
		}
		ways, ok := out[row]
		if !ok {
			continue // it took no tokens and cost nothing
		}
		i := slices.IndexFunc(ways, func(w Classification) bool {
			return w.Source == b.Source && w.TaxonomyVersionID == b.of.TaxonomyVersionID
		})
		if i < 0 {
			i, ways = len(ways), append(ways, Classification{Source: b.Source, TaxonomyVersionID: b.of.TaxonomyVersionID})
		}
		if w := &ways[i]; b.Confidence != nil {
			if w.MinConfidence == nil || *b.Confidence < *w.MinConfidence {
				w.MinConfidence = b.Confidence
			}
			if w.MaxConfidence == nil || *b.Confidence > *w.MaxConfidence {
				w.MaxConfidence = b.Confidence
			}
		}
		out[row] = ways
	}
	for _, ways := range out {
		slices.SortFunc(ways, func(a, b Classification) int {
			return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.TaxonomyVersionID, b.TaxonomyVersionID))
		})
	}
	return out
}

// ReadCall returns the breakdown of a call, by the id of its chat record.
func ReadCall(ctx context.Context, db *gorm.DB, key models.SessionKey, id uint) (Call, error) {
	return readCall(ctx, db, key, id, sizeLimit{maxCalls, maxBlocks})
}

func readCall(ctx context.Context, db *gorm.DB, key models.SessionKey, id uint, limit sizeLimit) (out Call, err error) {
	out.LedgerTotals = models.LedgerTotals{Calls: 1, Usage: []models.LedgerUsage{}}
	out.RawExpiredOn, err = readRaw(ctx, db, key, limit, func(l sessionLedger) {
		i := slices.IndexFunc(l.records, func(r *models.LLMChatRecord) bool { return r.ID == id })
		if i < 0 {
			return
		}
		r := l.records[i]
		if c := l.of[r]; c != nil {
			var b breakdown
			b.add(c, l.usage(c, r, l.price(r)))
			out.LedgerTotals, out.TaxonomyVersionID = b.totals(), b.taxonomy
			out.Classified = l.classified(c, out.Usage)
		}
	})
	return out, err
}

// ToolResult is a tool result in the context of a session. One that comes again
// behind another prefix, as after a compaction, is another one ("Counting
// blocks" in models/ledger.go).
type ToolResult struct {
	// CallID is the chat record of the call that first sent it, 0 when that call
	// is not known. At is when it was made.
	CallID   uint
	At       time.Time
	TurnID   string
	SubAgent bool // of a sub-agent of the session
	// Tool is "" when the client did not say. Server is its MCP server, or "".
	Tool, Server  string
	CategoryID    contextledger.CategoryID
	Bytes, Tokens int64
	Apportioned   bool // Tokens is an estimate
	// CarriedCalls is how many later calls sent it again, until a compaction or
	// the end of the session, and CarriedTokens what it came to in them.
	CarriedCalls, CarriedTokens int64
	Costs                       []ToolResultCost // by currency
	// Hits is how many hits are of it (Hit), if they were asked for.
	Hits int

	// Of toolResultsOf: ref is LedgerBlock.ToolRef, thread the sub-agent it
	// belongs to and requests those that sent it, of the ones asked for.
	ref, thread string
	requests    []toolFlag
	// For the rules: key is what it is known by, calls are the chat records of the
	// first maxEvidence calls that sent it, between firstAt and lastAt.
	key             resultKey
	calls           []uint
	firstAt, lastAt time.Time
}

// resultKey tells the tool results of a session apart.
type resultKey struct {
	fpVersion    int16
	keyID        int32
	thread, hash string
}

// ToolResultCost is what a result cost in the call that first sent it and in
// the later ones, in nano units.
type ToolResultCost struct {
	Currency       string
	First, Carried int64
}

func (t *ToolResult) cost() (sum int64) {
	for _, c := range t.Costs {
		sum += c.First + c.Carried
	}
	return sum
}

// ToolResults is a page of the tool results of a session.
type ToolResults struct {
	Page  []ToolResult
	Total int
	// The session's calls, and those whose results are known.
	Calls, CoveredCalls int64
	// RawExpiredOn is the day since when the results cannot be told, nil while
	// they can.
	RawExpiredOn      *time.Time
	TaxonomyVersionID uint
}

// ReadToolResults returns a page of the tool results of a session, those that
// cost most first. Their hits are counted from start, when the session started,
// and are not when that is zero.
func ReadToolResults(ctx context.Context, db *gorm.DB, key models.SessionKey, start time.Time, offset, limit int) (ToolResults, error) {
	return readToolResults(ctx, db, key, start, offset, limit, sizeLimit{maxCalls, maxBlocks})
}

// ReadToolCall returns the tool results of a session that answer one of the
// vendor's tool call ids, with the figures ReadToolResults has for them. There are
// several when the result came again behind another prefix. Total is how many
// results the session has.
func ReadToolCall(ctx context.Context, db *gorm.DB, key models.SessionKey, ids []string) (ToolResults, error) {
	keys, err := models.LedgerKeys(db.WithContext(ctx))
	if err != nil {
		return ToolResults{}, err
	}
	refs := map[int32]map[string]bool{} // by the key they were made with
	for id, k := range keys {
		refs[id] = map[string]bool{}
		for _, call := range ids {
			ref := k.ToolRef(call)
			refs[id][string(ref[:])] = true
		}
	}
	out, err := readResults(ctx, db, key, sizeLimit{maxCalls, maxBlocks}, func(l sessionLedger) ([]ToolResult, int) {
		all := l.toolResultsOf(nil, func() bool { return ctx.Err() == nil })
		total := len(all)
		return slices.Clip(slices.DeleteFunc(all, func(r ToolResult) bool { return !refs[r.key.keyID][r.ref] })), total
	})
	if err == nil {
		err = ctx.Err() // the results are not complete then
	}
	return out, err
}

func readToolResults(ctx context.Context, db *gorm.DB, key models.SessionKey, start time.Time, offset, limit int, size sizeLimit) (out ToolResults, err error) {
	var events []hitEvent
	if !start.IsZero() {
		if events, _, err = sessionEvents(db.WithContext(ctx), key, start, maxHitEvents); err != nil {
			return out, err
		}
	}
	return readResults(ctx, db, key, size, func(l sessionLedger) ([]ToolResult, int) {
		all := l.toolResultsOf(flagsOf(events), nil)
		for _, h := range hitsOf(events, all) {
			if h.Result != nil {
				h.Result.Hits++
			}
		}
		// A copy, so that the others can go.
		return slices.Clone(all[min(offset, len(all)):min(offset+limit, len(all))]), len(all)
	})
}

// readResults reads the results that pick takes, which also returns how many
// there are.
func readResults(ctx context.Context, db *gorm.DB, key models.SessionKey, size sizeLimit, pick func(sessionLedger) ([]ToolResult, int)) (out ToolResults, err error) {
	out.RawExpiredOn, err = readRaw(ctx, db, key, size, func(l sessionLedger) {
		out.Page, out.Total = pick(l)
		out.CoveredCalls = int64(len(l.of))
		for _, r := range l.records {
			if c := l.of[r]; c != nil {
				out.TaxonomyVersionID = c.TaxonomyVersionID
			}
		}
	})
	if err != nil {
		return out, err
	}
	if out.RawExpiredOn != nil {
		s, err := ReadSession(ctx, db, key)
		out.Calls, out.CoveredCalls = s.Calls, s.CoveredCalls
		return out, err
	}
	return out, requestOf(key).Records(db.WithContext(ctx)).Count(&out.Calls).Error
}

func (l sessionLedger) toolResults() []ToolResult { return l.toolResultsOf(nil, nil) }

// toolResultsOf notes which of the flags are of a result. It asks more, if there
// is one, before each call, and stops at the first false.
func (l sessionLedger) toolResultsOf(flags map[toolFlag]bool, more func() bool) []ToolResult {
	at := map[resultKey]int{}
	var out []ToolResult
	turns := l.turns(l.records)
	for n, r := range l.records {
		if more != nil && !more() {
			break
		}
		c := l.of[r]
		if c == nil {
			continue
		}
		blocks, _, costs := l.divide(c, r, l.price(r))
		for i, b := range blocks {
			if b.Kind != contextledger.KindToolResult {
				continue
			}
			by := l.covered[string(b.CallID)] // the call that brought the row
			k := resultKey{by.FPVersion, by.KeyID, by.ThreadID, string(b.ChainHash)}
			j, ok := at[k]
			if !ok {
				j = len(out)
				at[k] = j
				out = append(out, ToolResult{At: by.CalledAt.UTC(), TurnID: turns[n], SubAgent: by.ThreadID != "",
					Tool: b.tool, Server: contextledger.MCPServer(b.tool), CategoryID: b.CategoryID,
					Bytes: int64(b.Bytes), Tokens: int64(b.Tokens), Apportioned: b.Apportioned, ref: string(b.ToolRef), thread: by.ThreadID,
					key: k, firstAt: moment(r.TimeStamp)})
			}
			t := &out[j]
			if t.lastAt = moment(r.TimeStamp); len(t.calls) < maxEvidence {
				t.calls = append(t.calls, r.ID)
			}
			if f := (toolFlag{r.RequestID, t.ref}); flags[f] {
				t.requests = append(t.requests, f)
			}
			currency := currencyOf(r)
			p := slices.IndexFunc(t.Costs, func(c ToolResultCost) bool { return c.Currency == currency })
			if p < 0 {
				p = len(t.Costs)
				t.Costs = append(t.Costs, ToolResultCost{Currency: currency})
			}
			if b.isFirst(c) {
				t.CallID, t.TurnID = r.ID, turns[n]
				t.Costs[p].First += costs[i]
			} else {
				t.CarriedCalls++
				t.CarriedTokens += int64(b.Tokens)
				t.Costs[p].Carried += costs[i]
			}
		}
	}
	slices.SortStableFunc(out, func(a, b ToolResult) int {
		return cmp.Or(cmp.Compare(b.cost(), a.cost()), cmp.Compare(b.Tokens+b.CarriedTokens, a.Tokens+a.CarriedTokens), a.At.Compare(b.At))
	})
	return out
}

// GroupUsage adds up what a category took in all models, by currency, and by
// tool or not. What it took in several currencies stays apart.
func GroupUsage(usage []models.LedgerUsage, byTool bool) []models.LedgerUsage {
	sums := map[models.LedgerUsage]*models.LedgerAmounts{}
	for _, u := range usage {
		k := models.LedgerUsage{CategoryID: u.CategoryID, Currency: u.Currency}
		if byTool {
			k.Tool = u.Tool
		}
		if sums[k] == nil {
			sums[k] = &models.LedgerAmounts{}
		}
		addAmounts(sums[k], u.LedgerAmounts)
	}
	out := make([]models.LedgerUsage, 0, len(sums))
	for k, a := range sums {
		k.LedgerAmounts = *a
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b models.LedgerUsage) int {
		return cmp.Or(cmp.Compare(a.CategoryID, b.CategoryID), cmp.Compare(a.Tool, b.Tool), cmp.Compare(a.Currency, b.Currency))
	})
	return out
}

// CategoryName is what a category is called.
type CategoryName struct{ Key, Name string }

// CategoryNames returns the names of all categories: those of a taxonomy
// version, and for a category it does not have, that of the newest version that
// does.
func CategoryNames(ctx context.Context, db *gorm.DB, versionID uint) (map[contextledger.CategoryID]CategoryName, error) {
	db = db.WithContext(ctx)
	var keys []models.LedgerCategory
	if err := db.Find(&keys).Error; err != nil {
		return nil, err
	}
	out := make(map[contextledger.CategoryID]CategoryName, len(keys))
	for _, k := range keys {
		out[k.ID] = CategoryName{k.Key, k.Key}
	}
	var names []models.TaxonomyCategory
	err := db.Table("taxonomy_categories AS c").Select("c.*").
		Joins("JOIN taxonomy_versions AS v ON v.id = c.taxonomy_version_id AND v.published_at IS NOT NULL").
		Order("v.id").Scan(&names).Error
	done := map[contextledger.CategoryID]bool{}
	for _, n := range names { // else the last one stays
		if !done[n.CategoryID] {
			out[n.CategoryID] = CategoryName{out[n.CategoryID].Key, n.Name}
			done[n.CategoryID] = n.TaxonomyVersionID == versionID
		}
	}
	return out, err
}

// TaxonomyName is a taxonomy version as people know it.
type TaxonomyName struct {
	Name    string
	Version int
}

// TaxonomyNames returns the names of taxonomy versions by id.
func TaxonomyNames(ctx context.Context, db *gorm.DB, versionIDs []uint) (map[uint]TaxonomyName, error) {
	var found []struct {
		ID uint
		TaxonomyName
	}
	err := db.WithContext(ctx).Table("taxonomy_versions AS v").Select("v.id, v.version, t.name").
		Joins("JOIN taxonomies AS t ON t.id = v.taxonomy_id").Where("v.id IN ?", versionIDs).Scan(&found).Error
	out := make(map[uint]TaxonomyName, len(found))
	for _, f := range found {
		out[f.ID] = f.TaxonomyName
	}
	return out, err
}
