package ledger

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
)

// sessionRows are all rows of one session: its chat records and its raw ledger.
type sessionRows struct {
	records []models.LLMChatRecord
	calls   []models.LedgerCall
	blocks  []models.LedgerBlock
}

// rollups are what a session's rows come to. The rows they go in have no ids,
// and days are only this session's share of its App and user's.
type rollups struct {
	session *models.LedgerSessionRollup // nil without a call
	turns   []models.LedgerTurnRollup
	days    []models.LedgerDailyRollup
	// insights replace the stored ones when judged is set.
	insights []models.LedgerInsight
	judged   bool
}

// listPrice returns the list price a record was priced by; the zero value when
// it has none any more.
type listPrice func(*models.LLMChatRecord) models.ModelPrice

// roll computes the rollups of a session. The rules are in models/ledger.go.
// The same rows give the same result, in whatever order they are.
func roll(rows sessionRows, price listPrice) rollups {
	records := agentCalls(rows)
	if len(records) == 0 {
		return rollups{}
	}
	return sessionLedger{newLedger(rows, records), records, price}.roll()
}

// roll computes the rollups of a session with calls.
func (l sessionLedger) roll() rollups {
	records, price := l.records, l.price
	turnIDs := l.turns(records)

	first, last := records[0], records[len(records)-1]
	session := &models.LedgerSessionRollup{
		AppID: first.AppID, UserID: userOf(first), SessionID: first.SessionID,
		StartedAt: moment(first.TimeStamp), EndedAt: moment(last.TimeStamp),
	}
	whole := breakdown{}
	turns := map[string]*breakdown{}
	days := map[dayKey]*models.LedgerDailyRollup{}
	var out rollups
	for i, r := range records {
		// The first values seen, as in the session's work unit.
		session.AgentType = cmp.Or(session.AgentType, agentTypeOf(r))
		session.ProjectID = cmp.Or(session.ProjectID, r.ProjectID)
		session.TeamID = cmp.Or(session.TeamID, r.TeamID)

		at := moment(r.TimeStamp)
		turn := turns[turnIDs[i]]
		if turn == nil {
			turn = &breakdown{}
			turns[turnIDs[i]] = turn
			out.turns = append(out.turns, models.LedgerTurnRollup{
				AppID: session.AppID, UserID: session.UserID, SessionID: session.SessionID, TurnID: turnIDs[i], StartedAt: at,
			})
		}
		turn.endedAt = at

		call := l.of[r]
		var usage []models.LedgerUsage
		if call != nil {
			usage = l.usage(call, r, price(r))
		}
		whole.add(call, usage)
		turn.add(call, usage)
		addToDay(days, r, call, usage)
	}
	session.Turns = int64(len(out.turns))
	session.LedgerTotals, session.TaxonomyVersionID = whole.totals(), whole.taxonomy
	for i := range out.turns {
		t := &out.turns[i]
		b := turns[t.TurnID]
		t.LedgerTotals, t.TaxonomyVersionID, t.EndedAt = b.totals(), b.taxonomy, b.endedAt
	}
	out.session, out.days = session, sortedDays(days)
	return out
}

// agentCalls are the records that count, in order.
func agentCalls(rows sessionRows) []*models.LLMChatRecord {
	records := make([]*models.LLMChatRecord, 0, len(rows.records))
	for i := range rows.records {
		if r := &rows.records[i]; !r.InteractionType.OwnCall() {
			records = append(records, r)
		}
	}
	slices.SortFunc(records, func(a, b *models.LLMChatRecord) int {
		return cmp.Or(a.TimeStamp.Compare(b.TimeStamp), cmp.Compare(a.ID, b.ID))
	})
	return records
}

// moment is a time as both databases keep it.
func moment(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

func userOf(r *models.LLMChatRecord) uint { return valueOf(r.IdentityUserID) }

func valueOf(id *uint) uint {
	if id == nil {
		return 0
	}
	return *id
}

// agentTypeOf is the catalog id of the record's agent type, "" for none.
func agentTypeOf(r *models.LLMChatRecord) string {
	id := r.AgentTypeID
	if r.AgentTypeSource == string(authidentity.AgentTypeDeclared) {
		id = analytics.DeclaredAgentTypeID(id)
	}
	if len(id) > 64 { // the column's width; no catalog id is longer
		return ""
	}
	return id
}

// currencyOf is a record's currency. A price's can be any text; one that does
// not fit the column gets a short name of its own, so that it stays apart.
func currencyOf(r *models.LLMChatRecord) string {
	if len(r.Currency) <= 8 {
		return cmp.Or(r.Currency, "USD")
	}
	sum := sha256.Sum256([]byte(r.Currency))
	return "~" + hex.EncodeToString(sum[:])[:7]
}

// ledger is a session's raw ledger, linked up.
type ledger struct {
	covered map[string]*call                // by CallID
	of      map[*models.LLMChatRecord]*call // the covered call of a record
	// prompts are the calls that brought something new from the user.
	prompts map[*call]bool
	// called are the names in all tool calls, also of calls that are not covered,
	// and the namespaces of those names.
	called map[string]bool
	kinds  []kind
	// keys are those the hashes were made with, by id, for the insights. Only
	// loaded for a session with messages that the gateway changed.
	keys map[int32]*contextledger.Key
	// Reused by usage, for each call.
	context, static, blocks []*block
	tokens                  []int64
	split                   []contextledger.CacheSplit
	weights                 []float64
	costs                   []int64
	amounts                 []models.LedgerAmounts // by block.kind
}

// kind is what the blocks of a call are added up by.
type kind struct {
	category contextledger.CategoryID
	tool     string
}

type call struct {
	*models.LedgerCall
	parent, static *call // nil for no parent; static can be the call itself
	// Its own rows, in order. meta are the static ones that are client metadata.
	defs, meta, input, output []*block
	// metaFrom is the call whose meta rows are also this one's, nil for none.
	metaFrom *call
	linked   bool // metaFrom is set
}

type block struct {
	*models.LedgerBlock
	of    *call
	kind  int  // in ledger.kinds
	first bool // the row that counts of its content (models.CountedLedgerBlocks)
	// tool is the tool a result is of, "" when unknown and for other blocks.
	tool string
}

// newLedger links the rows up. records are the ones that count, in order.
func newLedger(rows sessionRows, records []*models.LLMChatRecord) *ledger {
	l := &ledger{covered: map[string]*call{}, of: map[*models.LLMChatRecord]*call{}, prompts: map[*call]bool{}, called: map[string]bool{}}
	calls := models.CoveredLedgerCalls(rows.calls)
	for id, c := range calls {
		l.covered[id] = &call{LedgerCall: c}
	}
	for _, c := range l.covered {
		c.parent, c.static = l.covered[string(c.ParentCallID)], l.covered[string(c.StaticCallID)]
	}

	blocks := slices.Clone(rows.blocks)
	slices.SortFunc(blocks, func(a, b models.LedgerBlock) int {
		return cmp.Or(a.CalledAt.Compare(b.CalledAt), slices.Compare(a.CallID, b.CallID), cmp.Compare(a.Part, b.Part), cmp.Compare(a.Ordinal, b.Ordinal))
	})
	first := map[*models.LedgerBlock]bool{}
	for _, b := range models.CountedLedgerBlocks(calls, blocks) {
		first[b] = true
	}
	// The name of the last call with a ToolRef in a thread, as a result often has
	// none. Some servers count their ids, so another thread or a later call can
	// have the same one.
	type toolRef struct{ thread, ref string }
	tools := map[toolRef]string{}
	type callKey struct {
		id string
		at int64
	}
	threads := map[callKey]string{} // of calls that are not covered too
	for _, c := range rows.calls {
		threads[callKey{string(c.CallID), c.CalledAt.UnixNano()}] = c.ThreadID
	}
	kinds := map[kind]int{}
	said := map[string]bool{} // what the user said, by thread and fingerprint
	for i := range blocks {
		row := &blocks[i]
		ref := toolRef{threads[callKey{string(row.CallID), row.CalledAt.UnixNano()}], string(row.ToolRef)}
		if row.Kind == contextledger.KindToolCall {
			if ref.ref != "" {
				tools[ref] = row.Name
			}
			l.called[row.Name] = true
			if space, _, ok := strings.Cut(row.Name, "/"); ok {
				l.called[space] = true
			}
		}
		c := l.covered[string(row.CallID)]
		if c == nil || !row.CalledAt.Equal(c.CalledAt) {
			continue
		}
		k := kind{row.CategoryID, toolOf(row, tools[ref])}
		n, ok := kinds[k]
		if !ok {
			n = len(l.kinds)
			kinds[k], l.kinds = n, append(l.kinds, k)
		}
		b := &block{LedgerBlock: row, of: c, kind: n, first: first[row]}
		if row.Kind == contextledger.KindToolResult {
			b.tool = cmp.Or(row.Name, tools[ref])
		}
		switch {
		case row.Part == contextledger.PartOutput:
			c.output = append(c.output, b)
		case row.Part == contextledger.PartInput:
			c.input = append(c.input, b)
			if row.CategoryID == contextledger.CategoryUserInput {
				// After a compaction, what was kept comes again behind another
				// prefix. It is no new prompt.
				id := c.ThreadID + "\x00" + string(row.Fingerprint)
				if b.first && (c.Delta == contextledger.DeltaAppend || !said[id]) {
					l.prompts[c] = true
				}
				said[id] = true
			}
		case row.Kind == contextledger.KindClientMeta:
			c.meta = append(c.meta, b)
		default:
			c.defs = append(c.defs, b)
		}
	}
	l.amounts = make([]models.LedgerAmounts, len(l.kinds))
	l.match(rows.calls, records)
	return l
}

// match pairs the records with their covered calls. Of several calls of one
// request to the same LLM, some may have no row: a record goes with a call that
// has its tokens, and what is left is paired in the order it was made.
func (l *ledger) match(rows []models.LedgerCall, records []*models.LLMChatRecord) {
	type key struct {
		request string
		llm     uint
	}
	calls := map[key][]*models.LedgerCall{}
	for i := range rows {
		k := key{rows[i].RequestID, rows[i].LLMID}
		calls[k] = append(calls[k], &rows[i])
	}
	for _, same := range calls {
		slices.SortFunc(same, func(a, b *models.LedgerCall) int {
			return cmp.Or(a.CalledAt.Compare(b.CalledAt), slices.Compare(a.CallID, b.CallID))
		})
	}
	paired := map[*models.LLMChatRecord]bool{}
	pair := func(fits func(*models.LLMChatRecord, *models.LedgerCall) bool) {
		for _, r := range records {
			k := key{r.RequestID, r.LLMID}
			if k.request == "" || paired[r] {
				continue
			}
			i := slices.IndexFunc(calls[k], func(c *models.LedgerCall) bool { return fits(r, c) })
			if i < 0 {
				continue
			}
			paired[r] = true
			if c := l.covered[string(calls[k][i].CallID)]; c != nil && c.LedgerCall == calls[k][i] {
				l.of[r] = c
			}
			calls[k] = slices.Delete(calls[k], i, i+1)
		}
	}
	pair(func(r *models.LLMChatRecord, c *models.LedgerCall) bool {
		return int64(r.PromptTokens) == c.UncachedTokens && int64(r.ResponseTokens) == c.OutputTokens &&
			int64(r.CacheReadPromptTokens) == c.CacheReadTokens && int64(r.CacheWritePromptTokens) == c.CacheWriteTokens
	})
	pair(func(*models.LLMChatRecord, *models.LedgerCall) bool { return true })
}

// toolOf is the tool a block belongs to, or its MCP server, "" for none. called
// is the name in the tool call a result belongs to.
func toolOf(b *models.LedgerBlock, called string) string {
	var name string
	switch b.Kind {
	case contextledger.KindToolDef, contextledger.KindToolCall:
		name = b.Name
	case contextledger.KindToolResult:
		name = cmp.Or(b.Name, called)
	}
	name = cmp.Or(contextledger.MCPServer(name), name)
	if name == models.LedgerOtherTools { // a client's tool can have any name
		name += "_"
	}
	return name
}

// keptTools are the tool names a rollup keeps apart, given what each took; nil
// for all of them. It does not depend on the order things are added up in.
func keptTools(tools map[string]models.LedgerAmounts) map[string]bool {
	delete(tools, "") // no tool
	if len(tools) <= models.LedgerToolLimit {
		return nil
	}
	tokens := func(a models.LedgerAmounts) int64 {
		return a.UncachedTokens + a.CacheReadTokens + a.CacheWriteTokens + a.OutputTokens
	}
	names := slices.SortedFunc(maps.Keys(tools), func(a, b string) int {
		return cmp.Or(cmp.Compare(tools[b].CostNanos, tools[a].CostNanos), cmp.Compare(tokens(tools[b]), tokens(tools[a])), cmp.Compare(a, b))
	})
	kept := map[string]bool{"": true}
	for _, name := range names[:models.LedgerToolLimit] {
		kept[name] = true
	}
	return kept
}

// addTool adds what a tool took, in whatever currency.
func addTool(tools map[string]models.LedgerAmounts, tool string, a models.LedgerAmounts) {
	sum := tools[tool]
	addAmounts(&sum, a)
	tools[tool] = sum
}

// turns are the turns the records belong to, which are in order of time. When
// the harness names none, one starts with each call of the main thread that
// brings a new prompt. The calls before the first turn belong to it.
func (l *ledger) turns(records []*models.LLMChatRecord) []string {
	out := make([]string, len(records))
	i := slices.IndexFunc(records, func(r *models.LLMChatRecord) bool { return r.TurnID != "" })
	named := i >= 0
	studio := func(r *models.LLMChatRecord) string { return "studio-" + strconv.FormatUint(uint64(r.ID), 10) }
	var turn string
	if named {
		turn = records[i].TurnID
	} else if len(records) > 0 {
		turn = studio(records[max(slices.IndexFunc(records, l.startsTurn), 0)])
	}
	for i, r := range records {
		switch {
		case named:
			turn = cmp.Or(r.TurnID, turn)
		case l.startsTurn(r):
			turn = studio(r)
		}
		out[i] = turn
	}
	return out
}

func (l *ledger) startsTurn(r *models.LLMChatRecord) bool {
	c := l.of[r]
	return c != nil && c.ThreadID == "" && l.prompts[c] && (r.RequestClass == "" || r.RequestClass == models.RequestClassMain)
}

// blocksOf are the blocks of a call's request, those it kept from earlier calls
// included, in the order the vendor sees them. The result is valid until the
// next call.
func (l *ledger) blocksOf(c *call) []*block {
	l.static = append(l.static[:0], c.static.defs...)
	if m := metaOf(c); m != nil {
		// Its rows can be of another call than the others, so their ordinals do not
		// compare. The header is the first block of the system prompt, which comes
		// after the tools.
		i := slices.IndexFunc(l.static, func(b *block) bool { return b.Kind != contextledger.KindToolDef })
		if i < 0 {
			i = len(l.static)
		}
		l.static = slices.Insert(l.static, i, m.meta...)
	}
	// From the last message back to the first: of each earlier call, the rows
	// that were kept. It ends, as a call is covered only after its parent
	// (models.CoveredLedgerCalls).
	l.context = l.context[:0]
	for from, n := c, math.MaxInt; from != nil && n > 0; from, n = from.parent, min(n, from.KeptBlocks) {
		for _, b := range slices.Backward(from.input) {
			if b.Ordinal < n {
				l.context = append(l.context, b)
			}
		}
	}
	slices.Reverse(l.context)
	l.blocks = append(append(l.blocks[:0], l.static...), l.context...)
	return l.blocks
}

// metaOf is the call whose client metadata c sent: its own when that is new or
// changed, else its parent's. A call has none when its other static blocks are
// all it has.
func metaOf(c *call) *call {
	var path []*call
	at := c
	for ; at != nil && !at.linked; at = at.parent {
		path = append(path, at)
	}
	var from *call
	if at != nil {
		from = at.metaFrom
	}
	for _, p := range slices.Backward(path) {
		switch {
		case len(p.meta) > 0:
			from = p
		case p.StaticBlocks <= len(p.static.defs):
			from = nil
		}
		p.metaFrom, p.linked = from, true
	}
	return c.metaFrom
}

// divide divides the cost of a record's call and the vendor's token counts among
// the blocks of its request. costs, in nano units, has those of the response's
// blocks after them. All are valid until the next call.
func (l *ledger) divide(c *call, r *models.LLMChatRecord, price models.ModelPrice) (blocks []*block, split []contextledger.CacheSplit, costs []int64) {
	blocks = l.blocksOf(c)
	l.tokens = l.tokens[:0]
	for _, b := range blocks {
		l.tokens = append(l.tokens, int64(b.Tokens))
	}
	l.split = contextledger.SplitCache(l.split, l.tokens, c.CacheReadTokens, c.CacheWriteTokens)
	split = l.split

	// The price today divides what the call cost then.
	weigh := func(p rates) (sum float64) {
		l.weights = l.weights[:0]
		for _, s := range split {
			sum += float64(s.Read)*p.read + float64(s.Write)*p.write + float64(s.Uncached)*p.input
			l.weights = append(l.weights, sum)
		}
		for _, b := range c.output {
			sum += float64(b.Tokens) * p.output
			l.weights = append(l.weights, sum)
		}
		return sum
	}
	sum := weigh(ratesOf(r.Vendor, price, c.LedgerCall))
	if sum <= 0 {
		sum = weigh(usualRates)
	}
	cost, given := nanos(r.Cost), int64(0)
	l.costs = l.costs[:0]
	for i, weight := range l.weights {
		upTo := cost
		if i < len(l.weights)-1 {
			upTo = 0
			if sum > 0 {
				upTo = int64(math.Round(float64(cost) * (weight / sum)))
			}
		}
		l.costs = append(l.costs, upTo-given)
		given = upTo
	}
	return blocks, split, l.costs
}

// isFirst reports whether a call is the one that brought a block of it.
func (b *block) isFirst(c *call) bool { return b.first && b.of == c }

// usage is what the call of a record spent on each kind of content.
func (l *ledger) usage(c *call, r *models.LLMChatRecord, price models.ModelPrice) []models.LedgerUsage {
	blocks, split, costs := l.divide(c, r, price)
	clear(l.amounts)
	for i, b := range blocks {
		addInput(&l.amounts[b.kind], b, c, split[i], costs[i])
	}
	for i, b := range c.output {
		a := &l.amounts[b.kind]
		a.OutputTokens += int64(b.Tokens)
		a.CostNanos += costs[len(blocks)+i]
		if b.Apportioned {
			a.ApportionedTokens += int64(b.Tokens)
		}
	}

	var out []models.LedgerUsage
	var written, hour int64 // up to and with this kind
	for i, a := range l.amounts {
		if a != (models.LedgerAmounts{}) {
			if a.CacheWriteTokens > 0 {
				// Which blocks were written for an hour is not known, so each kind has
				// its share. They add up to the call's.
				written += a.CacheWriteTokens
				upTo := int64(math.Round(float64(written) * hourShare(c.LedgerCall)))
				a.CacheWrite1hTokens, hour = new(upTo-hour), upTo
			}
			k := l.kinds[i]
			out = append(out, models.LedgerUsage{CategoryID: k.category, Tool: k.tool,
				LLMID: r.LLMID, Model: models.BoundTraceIdentity(r.Name), Currency: currencyOf(r), LedgerAmounts: a})
		}
	}
	return out
}

// addInput adds what a block of a call's request took.
func addInput(a *models.LedgerAmounts, b *block, c *call, s contextledger.CacheSplit, cost int64) {
	a.CacheReadTokens += s.Read
	a.CacheWriteTokens += s.Write
	a.UncachedTokens += s.Uncached
	a.CostNanos += cost
	if b.isFirst(c) {
		a.Blocks++
		a.Bytes += int64(b.Bytes)
	} else {
		a.CarriedTokens += int64(b.Tokens)
		a.CarriedCostNanos += cost
	}
	if b.Apportioned {
		a.ApportionedTokens += int64(b.Tokens)
	}
}

// rates are prices per token. Only how they relate matters.
type rates struct{ input, read, write, output float64 }

// usualRates are how the vendors' prices usually relate, for a call without a
// price today.
var usualRates = rates{input: 1, read: 0.1, write: 1.25, output: 5}

func ratesOf(vendor string, p models.ModelPrice, c *models.LedgerCall) rates {
	write, read := models.CachePricesFor(vendor, p.CPIT, p.CacheWritePT, p.CacheReadPT)
	// Which blocks were written for an hour is not known.
	write += hourShare(c) * (models.CacheWrite1hPriceFor(write, p.CacheWrite1hPT) - write)
	return rates{input: max(p.CPIT, 0), read: max(read, 0), write: max(write, 0), output: max(p.CPT, 0)}
}

// hourShare is the share of a call's cache writes that is kept for an hour.
func hourShare(c *models.LedgerCall) float64 {
	if c.CacheWriteTokens <= 0 {
		return 0
	}
	return min(max(float64(c.CacheWrite1hTokens)/float64(c.CacheWriteTokens), 0), 1)
}

// nanosPerCost is LLMChatRecord.Cost's unit, a 10000th of the currency's.
const nanosPerCost = 100_000

// nanos is a stored cost in nano units. An edge's can be anything.
func nanos(cost float64) int64 {
	if !(cost > 0 && cost < math.MaxInt64/nanosPerCost/1000) {
		return 0
	}
	return int64(math.Round(cost * nanosPerCost))
}

// breakdown adds up calls.
type breakdown struct {
	calls, covered, reasoning int64
	usage                     map[usageKey]*models.LedgerAmounts
	taxonomy                  uint
	endedAt                   time.Time
}

type usageKey struct {
	kind
	llm             uint
	model, currency string
}

// add adds a call, nil for one that is not covered.
func (b *breakdown) add(c *call, usage []models.LedgerUsage) {
	b.calls++
	if c == nil {
		return
	}
	b.covered++
	b.taxonomy = c.TaxonomyVersionID
	if c.ReasoningTokens != nil {
		b.reasoning += *c.ReasoningTokens
	}
	if b.usage == nil {
		b.usage = map[usageKey]*models.LedgerAmounts{}
	}
	for _, u := range usage {
		k := usageKey{kind{u.CategoryID, u.Tool}, u.LLMID, u.Model, u.Currency}
		if b.usage[k] == nil {
			b.usage[k] = &models.LedgerAmounts{}
		}
		addAmounts(b.usage[k], u.LedgerAmounts)
	}
}

// limited is the usage with at most LedgerToolLimit tools.
func (b *breakdown) limited() map[usageKey]*models.LedgerAmounts {
	tools := map[string]models.LedgerAmounts{}
	for k, a := range b.usage {
		addTool(tools, k.tool, *a)
	}
	kept := keptTools(tools)
	if kept == nil {
		return b.usage
	}
	out := map[usageKey]*models.LedgerAmounts{}
	for k, a := range b.usage {
		if !kept[k.tool] {
			k.tool = models.LedgerOtherTools
		}
		if out[k] == nil {
			out[k] = &models.LedgerAmounts{}
		}
		addAmounts(out[k], *a)
	}
	return out
}

func (b *breakdown) totals() models.LedgerTotals {
	t := models.LedgerTotals{Calls: b.calls, CoveredCalls: b.covered, ReasoningTokens: b.reasoning, Usage: []models.LedgerUsage{}}
	priced, all := map[string]bool{}, map[string]bool{}
	for k, a := range b.limited() {
		t.Usage = append(t.Usage, models.LedgerUsage{CategoryID: k.category, Tool: k.tool, LLMID: k.llm, Model: k.model, Currency: k.currency, LedgerAmounts: *a})
		addAmounts(&t.LedgerAmounts, *a)
		all[k.currency] = true
		if a.CostNanos != 0 {
			priced[k.currency] = true
		}
	}
	slices.SortFunc(t.Usage, func(a, b models.LedgerUsage) int {
		return cmp.Or(cmp.Compare(a.CategoryID, b.CategoryID), cmp.Compare(a.Tool, b.Tool), cmp.Compare(a.LLMID, b.LLMID),
			cmp.Compare(a.Model, b.Model), cmp.Compare(a.Currency, b.Currency))
	})
	if len(priced) == 0 {
		priced = all // all of it was free
	}
	if len(priced) == 1 {
		for t.Currency = range priced {
		}
	} else {
		t.CostNanos, t.CarriedCostNanos = 0, 0
	}
	t.CacheWrite1hTokens = nil // only Usage has it (models.LedgerAmounts)
	return t
}

func addAmounts(to *models.LedgerAmounts, a models.LedgerAmounts) {
	to.CacheWrite1hTokens = addHourWrites(*to, a)
	to.Blocks += a.Blocks
	to.Bytes += a.Bytes
	to.UncachedTokens += a.UncachedTokens
	to.CacheReadTokens += a.CacheReadTokens
	to.CacheWriteTokens += a.CacheWriteTokens
	to.OutputTokens += a.OutputTokens
	to.CarriedTokens += a.CarriedTokens
	to.ApportionedTokens += a.ApportionedTokens
	to.CostNanos += a.CostNanos
	to.CarriedCostNanos += a.CarriedCostNanos
}

// addHourWrites is the sum of what two amounts wrote for an hour: nil when it is
// not known of one that wrote anything.
func addHourWrites(a, b models.LedgerAmounts) *int64 {
	switch {
	case b.CacheWriteTokens == 0:
		return a.CacheWrite1hTokens
	case a.CacheWriteTokens == 0:
		return b.CacheWrite1hTokens
	case a.CacheWrite1hTokens == nil || b.CacheWrite1hTokens == nil:
		return nil
	}
	return new(*a.CacheWrite1hTokens + *b.CacheWrite1hTokens)
}

// dayKey is the primary key of a daily rollup.
type dayKey struct {
	day                      time.Time
	user, app, project, team uint
	agentType                string
	usageKey
}

func dayKeyOf(d *models.LedgerDailyRollup) dayKey {
	return dayKey{d.Day, d.UserID, d.AppID, d.ProjectID, d.TeamID, d.AgentType,
		usageKey{kind{d.CategoryID, d.Tool}, d.LLMID, d.Model, d.Currency}}
}

// addToDay adds a call to its day: one row counts it and others, one for each
// kind of content, have its amounts.
func addToDay(days map[dayKey]*models.LedgerDailyRollup, r *models.LLMChatRecord, c *call, usage []models.LedgerUsage) {
	base := dayOf(r)
	count := base
	count.CategoryID, count.Calls = contextledger.CategoryNone, 1
	if c != nil {
		count.CoveredCalls = 1
	}
	mergeDay(days, count)
	for _, u := range usage {
		row := base
		row.CategoryID, row.Tool, row.LedgerAmounts = u.CategoryID, u.Tool, u.LedgerAmounts
		mergeDay(days, row)
	}
}

// dayOf is the daily rollup of a record's day, without figures.
func dayOf(r *models.LLMChatRecord) models.LedgerDailyRollup {
	return models.LedgerDailyRollup{
		Day: r.TimeStamp.UTC().Truncate(24 * time.Hour), UserID: userOf(r), AppID: r.AppID,
		ProjectID: valueOf(r.ProjectID), TeamID: valueOf(r.TeamID), AgentType: agentTypeOf(r),
		LLMID: r.LLMID, Model: models.BoundTraceIdentity(r.Name), Currency: currencyOf(r),
	}
}

func mergeDay(days map[dayKey]*models.LedgerDailyRollup, row models.LedgerDailyRollup) {
	k := dayKeyOf(&row)
	have := days[k]
	if have == nil {
		kept := row // so that only a new one is allocated
		days[k] = &kept
		return
	}
	have.Calls += row.Calls
	have.CoveredCalls += row.CoveredCalls
	addAmounts(&have.LedgerAmounts, row.LedgerAmounts)
}

// limitTools leaves the rows of a day at most LedgerToolLimit tools.
func limitTools(rows []models.LedgerDailyRollup) []models.LedgerDailyRollup {
	tools := map[string]models.LedgerAmounts{}
	for _, row := range rows {
		addTool(tools, row.Tool, row.LedgerAmounts)
	}
	kept := keptTools(tools)
	if kept == nil {
		return rows
	}
	out := map[dayKey]*models.LedgerDailyRollup{}
	for _, row := range rows {
		if !kept[row.Tool] {
			row.Tool = models.LedgerOtherTools
		}
		mergeDay(out, row)
	}
	return sortedDays(out)
}

func sortedDays(days map[dayKey]*models.LedgerDailyRollup) []models.LedgerDailyRollup {
	out := make([]models.LedgerDailyRollup, 0, len(days))
	for _, row := range days {
		out = append(out, *row)
	}
	slices.SortFunc(out, func(a, b models.LedgerDailyRollup) int {
		return cmp.Or(a.Day.Compare(b.Day), cmp.Compare(a.UserID, b.UserID), cmp.Compare(a.AppID, b.AppID),
			cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.TeamID, b.TeamID), cmp.Compare(a.AgentType, b.AgentType),
			cmp.Compare(a.LLMID, b.LLMID), cmp.Compare(a.Model, b.Model), cmp.Compare(a.CategoryID, b.CategoryID),
			cmp.Compare(a.Tool, b.Tool), cmp.Compare(a.Currency, b.Currency))
	})
	return out
}
