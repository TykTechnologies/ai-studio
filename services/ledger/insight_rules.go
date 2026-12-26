package ledger

import (
	"bytes"
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
)

// Rules on what a harness sends with every call, and where: the prompt cache,
// the definitions of MCP tools, and the model.

const (
	missedTokens = 2000
	// usualLifetime is after how long without use a vendor that names no lifetime
	// has probably dropped a prefix.
	usualLifetime = 10 * time.Minute
)

// Why a call missed the cache.
const (
	missOtherModel = "other_model"      // another LLM, vendor or model
	missChanged    = "prefix_changed"   // caused by the harness or the gateway
	missExpired    = "expired"          // after the lifetime of the cache markers
	missMayExpired = "probably_expired" // the vendor names no lifetime
)

const (
	byHarness = "harness"
	byGateway = "gateway"
)

// cacheMisses finds the calls that read at least missedTokens less from the
// vendor's cache than the call they go on from had left there, by cause. What
// they paid for those tokens above the price of a read is wasted. A miss that
// nothing here explains is no insight: the vendors miss their caches at times,
// and a changed vendor credential cannot be seen.
func cacheMisses(s *judged) (out []finding) {
	last, used := map[messages]*call{}, map[cache][]*call{}
	found := map[string]*finding{}
	for _, r := range s.records {
		s.check()
		c := s.of[r]
		if c == nil {
			continue
		}
		in := cache{c.ThreadID, c.LLMID, c.Vendor, c.Model}
		recent := used[in]
		before, byTheGateway := goesOnFrom(c, last), false
		var sent []*block // the messages of c
		for _, b := range recent {
			s.check()
			if before != nil && b.MessageBlocks <= before.MessageBlocks || b.ChainHashReceived == nil && c.ChainHashReceived == nil {
				continue
			}
			if sent == nil {
				s.blocksOf(c)
				sent = s.context
			}
			if gatewayChangedMessages(b, c, sent, s.keys[c.KeyID]) {
				before, byTheGateway = b, true
			}
		}
		var lastUse *call
		if len(recent) > 0 {
			lastUse = recent[0]
		}
		last[messages{c.ThreadID, string(c.ChainHash)}] = c
		used[in] = append([]*call{c}, recent[:min(len(recent), recentCalls-1)]...)
		if before == nil {
			continue
		}
		missed := min(before.CacheReadTokens+before.CacheWriteTokens, c.UncachedTokens+c.CacheReadTokens+c.CacheWriteTokens) - c.CacheReadTokens
		if missed < missedTokens {
			continue
		}
		cause, by, changed := missCause(before, lastUse, c, byTheGateway)
		if cause == "" {
			continue
		}
		key := cause + "/" + by + "/" + strings.Join(changed, ",")
		f := found[key]
		if f == nil {
			f = &finding{key: key, details: map[string]any{"cause": cause, "caused_by": by, "changed": changed}}
			found[key] = f
		}
		f.call(r)
		f.tokens += missed
		f.costs = addCost(f.costs, ToolResultCost{Currency: currencyOf(r), First: missCost(c, r, s.price(r), missed)})
	}
	for _, f := range found {
		out = append(out, *f)
	}
	return out
}

// messages are the messages of a call, and cache is where a thread's calls to a
// model are cached.
type (
	messages struct{ thread, chain string }
	cache    struct {
		thread        string
		llm           uint
		vendor, model string
	}
)

// recentCalls is how many calls to the same cache are looked at for one whose
// messages the gateway changed, as many as an edge remembers to tell what a call
// goes on from. A harness makes calls of its own in between. With more of them the
// miss is not reported.
const recentCalls = 4

// goesOnFrom is the earlier call whose messages a call starts with, all of them,
// as they were sent to the vendor, nil for none: what follows a compaction is a
// new prompt. last has the last call with the same messages.
func goesOnFrom(c *call, last map[messages]*call) *call {
	if c.Delta != contextledger.DeltaFirst {
		if c.Delta == contextledger.DeltaRewrite {
			return nil
		}
		return c.parent
	}
	// To another model, or after a restart of the edge.
	for _, b := range slices.Backward(c.input) {
		if before := last[messages{c.ThreadID, string(b.ChainHash)}]; before != nil {
			return before
		}
	}
	return nil
}

// gatewayChangedMessages reports whether a call does not start with the messages
// that an earlier one sent although the caller had sent the same ones. Of what the
// caller sent, only a hash of all messages is stored. It is that of the earlier
// call and the messages added since if the caller changed nothing and the gateway
// left the added ones alone; else nothing is proven. sent are the messages of c,
// all of them. key is the one the hashes were made with, nil when it is not known.
func gatewayChangedMessages(before, c *call, sent []*block, key *contextledger.Key) bool {
	n := before.MessageBlocks
	if n < 1 || n > len(sent) || len(sent) != c.MessageBlocks {
		return false
	}
	last := sent[n-1] // of the messages both have
	if bytes.Equal(last.ChainHash, before.ChainHash) {
		return false
	}
	had := received(before.ChainHashReceived, before.ChainHash)
	if c.ChainHashReceived == nil {
		return bytes.Equal(last.ChainHash, had)
	}
	chain, ok := storedHash(had)
	if key == nil || !ok {
		return false
	}
	for _, b := range sent[n:] {
		added, ok := storedHash(b.Fingerprint)
		if !ok {
			return false
		}
		chain = key.Chain(chain, added)
	}
	return bytes.Equal(chain[:], c.ChainHashReceived)
}

// storedHash is a stored hash, not ok when it has another length than one.
func storedHash(stored []byte) (h contextledger.Hash, ok bool) {
	return h, copy(h[:], stored) == len(h) && len(stored) == len(h)
}

// missCause tells why a call did not read what the one before had left in the
// cache, "" when nothing explains it. changed are the parts of the request that
// differ, of those that by changed. lastUse is the last call before it in the same
// cache. messagesChanged is gatewayChangedMessages for before.
func missCause(before, lastUse, c *call, messagesChanged bool) (cause, by string, changed []string) {
	changed = []string{}
	if before.LLMID != c.LLMID || before.Vendor != c.Vendor || before.Model != c.Model {
		return missOtherModel, "", changed
	}
	var gateway []string
	part := func(name string, of func(*call) (sent, had []byte)) {
		sent, had := of(c)
		sentBefore, hadBefore := of(before)
		if bytes.Equal(sentBefore, sent) {
			return
		}
		if lastUse != nil { // the change can be older than that
			if sentLast, _ := of(lastUse); bytes.Equal(sentLast, sent) {
				return
			}
		}
		if bytes.Equal(hadBefore, had) {
			gateway = append(gateway, name)
		} else {
			changed = append(changed, name)
		}
	}
	part("tools_or_system", func(c *call) (sent, had []byte) {
		return c.StaticDigest, received(c.StaticDigestReceived, c.StaticDigest)
	})
	part("settings", func(c *call) (sent, had []byte) {
		return c.SettingsDigest, received(c.SettingsDigestReceived, c.SettingsDigest)
	})
	part("prompt_cache_key", func(c *call) (sent, had []byte) { return c.PromptCacheKey, c.PromptCacheKeyReceived })
	if messagesChanged {
		gateway = append(gateway, "messages")
	}
	lifetime, known := cacheLifetimeOf(before)
	switch {
	case len(changed) > 0:
		return missChanged, byHarness, changed
	case len(gateway) > 0:
		return missChanged, byGateway, gateway
	case lastUse == nil || c.CalledAt.Sub(lastUse.CalledAt) <= lifetime:
		return "", "", changed
	case known:
		return missExpired, "", changed
	}
	return missMayExpired, "", changed
}

// received is a digest of the request as the caller sent it, which is stored only
// when the gateway changed it.
func received(digest, sent []byte) []byte {
	if digest != nil {
		return digest
	}
	return sent
}

// cacheLifetimeOf is how long what a call wrote stays in the cache, by its
// shortest marker. known is false when the vendor decides.
func cacheLifetimeOf(c *call) (lifetime time.Duration, known bool) {
	for _, m := range c.CacheMarkers {
		ttl := time.Duration(m.TTLSeconds) * time.Second
		if ttl == 0 && c.WireFormat == contextledger.FormatAnthropic {
			ttl = 5 * time.Minute
		}
		if ttl > 0 && (lifetime == 0 || ttl < lifetime) {
			lifetime = ttl
		}
	}
	return cmp.Or(lifetime, usualLifetime), lifetime > 0
}

// missCost is what a call's missed tokens cost above the price of a cache read.
func missCost(c *call, r *models.LLMChatRecord, price models.ModelPrice, missed int64) int64 {
	weigh := func(p rates) (all, extra float64) {
		write := min(missed, c.CacheWriteTokens)
		return float64(c.UncachedTokens)*p.input + float64(c.CacheReadTokens)*p.read + float64(c.CacheWriteTokens)*p.write + float64(c.OutputTokens)*p.output,
			float64(write)*(p.write-p.read) + float64(missed-write)*(p.input-p.read)
	}
	all, extra := weigh(ratesOf(r.Vendor, price, c.LedgerCall))
	if all <= 0 {
		all, extra = weigh(usualRates)
	}
	if all <= 0 || extra <= 0 {
		return 0
	}
	return int64(float64(nanos(r.Cost)) * (extra / all))
}

const (
	mcpCalls        = 5
	mcpUnusedTokens = 2000
	mcpTokens       = 10_000
)

// mcpDefinitions finds the MCP servers whose tool definitions went with mcpCalls
// or more calls and took mcpTokens of one, or mcpUnusedTokens by tools that were
// never called. The definitions of those are wasted.
func mcpDefinitions(s *judged) (out []finding) {
	if !slices.ContainsFunc(s.kinds, func(k kind) bool { return k.category == contextledger.CategoryMCPToolDefs }) {
		return nil
	}
	type server struct {
		finding
		last            *models.LLMChatRecord
		tokens, unused  int64 // of the last call
		most, mostNever int64 // of any call
		tools, never    int
	}
	servers := map[string]*server{}
	tools := s.mcpTools(func(r *models.LLMChatRecord, b *block, name string) {
		s.check()
		v := servers[name]
		if v == nil {
			v = &server{finding: finding{key: name}}
			servers[name] = v
		}
		if v.last != r {
			v.call(r)
			v.last, v.tokens, v.unused = r, 0, 0
		}
		v.tokens += int64(b.Tokens)
		if !s.called[b.Name] {
			v.unused += int64(b.Tokens)
		}
		v.most, v.mostNever = max(v.most, v.tokens), max(v.mostNever, v.unused)
	})
	for _, t := range tools {
		v := servers[t.Server]
		v.tools++
		if t.Called {
			continue
		}
		v.never++
		for _, u := range t.Defs {
			v.finding.tokens += u.UncachedTokens + u.CacheReadTokens + u.CacheWriteTokens
			v.costs = addCost(v.costs, ToolResultCost{Currency: u.Currency, First: u.CostNanos})
		}
	}
	for name, v := range servers {
		if v.calls < mcpCalls || v.most < mcpTokens && v.mostNever < mcpUnusedTokens {
			continue
		}
		v.details = map[string]any{"server": name, "tools": v.tools, "unused_tools": v.never, "definition_tokens": v.most, "unused_tokens": v.mostNever}
		out = append(out, v.finding)
	}
	return out
}

const (
	smallTurns  = 3
	smallInput  = 1000
	smallOutput = 300
)

// topModel finds smallTurns or more turns of the main thread that were one short
// question and one short answer without a tool, by a model of which the vendor
// has one for a third of the price or less. It tells what they cost and claims no
// waste: whether the other model answers as well is not known.
func topModel(s *judged) (out []finding) {
	size := map[string]int{}
	for n, turn := range s.turnIDs {
		if s.records[n].RequestClass != models.RequestClassAuxiliary { // a title, or a suggestion
			size[turn]++
		}
	}
	type model struct{ name, currency string }
	type turns struct {
		finding
		tokens, cost int64
	}
	found := map[model]*turns{}
	isTool := func(b *block) bool {
		return b.Kind == contextledger.KindToolCall || b.Kind == contextledger.KindToolResult
	}
	for n, r := range s.records {
		s.check()
		c := s.of[r]
		if c == nil || size[s.turnIDs[n]] > 1 || c.ThreadID != "" || r.RequestClass != "" && r.RequestClass != models.RequestClassMain ||
			c.OutputTokens >= smallOutput || slices.ContainsFunc(c.input, isTool) || slices.ContainsFunc(c.output, isTool) {
			continue
		}
		var added int64
		for _, b := range c.input {
			added += int64(b.Tokens)
		}
		if added >= smallInput || !s.cheaper(s.price(r)) {
			continue
		}
		k := model{models.BoundTraceIdentity(r.Name), currencyOf(r)}
		t := found[k]
		if t == nil {
			t = &turns{finding: finding{key: k.name + "/" + k.currency}}
			found[k] = t
		}
		t.call(r)
		t.tokens += c.UncachedTokens + c.CacheReadTokens + c.CacheWriteTokens + c.OutputTokens
		t.cost += nanos(r.Cost)
	}
	for k, t := range found {
		if t.calls >= smallTurns {
			t.details = map[string]any{"model": k.name, "tokens": t.tokens, "cost": float64(t.cost) / 1e9, "currency": k.currency}
			out = append(out, t.finding)
		}
	}
	return out
}
