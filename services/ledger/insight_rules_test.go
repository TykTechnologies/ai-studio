package ledger

import (
	"encoding/base64"
	"fmt"
	"math"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ofRule are the insights of a rule on a session.
func ofRule(g *gateway, name string) (out []models.LedgerInsight) {
	for _, i := range judge(rawLedger(g.arrived()), func(models.ModelPrice) bool { return true }, rules) {
		if i.Rule == name {
			out = append(out, i)
		}
	}
	return out
}

// cached is a conversation whose first call left tokens in the cache, and whose
// next call reads them.
func cached(t *testing.T, tokens int64) *talk { return cachedAs(t, tokens, nil) }

// cachedAs is one of which the caller had sent received.
func cachedAs(t *testing.T, tokens int64, received func(string) string) *talk {
	k := newTalk(newGateway(t))
	k.received = received
	k.system, k.cost = strings.Repeat("s", 20_000), 10000
	k.marker = obj{"type": "ephemeral"}
	k.write = tokens
	k.say("one")
	k.read, k.write = tokens, 0
	k.say("two")
	return k
}

func TestCacheMisses(t *testing.T) {
	const tokens = 10_000
	// redact is a gateway that changes what the caller had sent in this way.
	redact := func(sent, had string) func(string) string {
		return func(body string) string { return strings.Replace(body, sent, had, 1) }
	}
	for name, tt := range map[string]struct {
		want string // cause, caused_by and changed, "" for no insight
		do   func(k *talk)
	}{
		"other tools":         {"prefix_changed harness [tools_or_system]", func(k *talk) { k.tools = k.tools[1:] }},
		"tools in new order":  {"prefix_changed harness [tools_or_system]", func(k *talk) { k.tools = []obj{k.tools[1], k.tools[0], k.tools[2]} }},
		"other settings":      {"prefix_changed harness [settings]", func(k *talk) { k.settings = obj{"tool_choice": obj{"type": "any"}} }},
		"both":                {"prefix_changed harness [tools_or_system settings]", func(k *talk) { k.tools, k.settings = k.tools[1:], obj{"tool_choice": obj{"type": "any"}} }},
		"after a pause too":   {"prefix_changed harness [tools_or_system]", func(k *talk) { k.tools, k.at = k.tools[1:], k.at.Add(time.Hour) }},
		"the gateway's tools": {"prefix_changed gateway [tools_or_system]", func(k *talk) { k.tools[0]["name"] = "Read2"; k.received = redact("Read2", "Read") }},
		"the gateway's settings": {"prefix_changed gateway [settings]", func(k *talk) {
			k.settings, k.received = obj{"tool_choice": obj{"type": "any"}}, redact(`"tool_choice":{"type":"any"}`, `"x":1`)
		}},
		"both sides": {"prefix_changed harness [settings]", func(k *talk) {
			k.settings = obj{"tool_choice": obj{"type": "any"}}
			k.tools[0]["name"] = "Read2"
			k.received = redact("Read2", "Read")
		}},
		"no longer redacted": {"prefix_changed gateway [messages]", func(k *talk) {
			*k = *cachedAs(t, tokens, redact("one", "secret"))
			k.read, k.sent[2], k.received = 0, user("secret"), nil
		}},
		"redacted from now on": {"prefix_changed gateway [messages]", func(k *talk) { k.sent[2] = user("[removed]"); k.received = redact("[removed]", "one") }},
		"another model":        {"other_model  []", func(k *talk) { k.model = "m2" }},
		"a pause":              {"expired  []", func(k *talk) { k.at = k.at.Add(5 * time.Minute) }},
		"after a restart":      {"expired  []", func(k *talk) { k.at = k.at.Add(5 * time.Minute); k.restart(1) }},

		"nothing that is known":    {"", func(*talk) {}},
		"a compaction":             {"", func(k *talk) { k.sent = []obj{user(reminder)}; k.at = k.at.Add(time.Hour) }},
		"messages the harness cut": {"", func(k *talk) { k.sent[2] = user("[cut]") }},
		"history that was edited": {"", func(k *talk) {
			k.at, k.tools = k.at.Add(time.Hour), k.tools[1:]
			k.read = tokens
			k.say("after a pause, with other tools")
			k.read, k.sent[4] = 0, user("[cut]")
		}},
		"the harness cut, the gateway redacts the next": {"", func(k *talk) {
			k.sent[2] = user("[cut]")
			k.sent = append(k.sent, user("my password is [removed]"))
			k.received = redact("[removed]", "secret")
		}},
		"changed by both and alike": {"", func(k *talk) { k.received = redact("one", "secret") }},
		"a sub-agent":               {"", func(k *talk) { k.thread, k.tools = "agent-1", k.tools[1:] }},
	} {
		k := cached(t, tokens)
		k.read = 0
		tt.do(k)
		missed := k.say("three")
		k.received = nil
		got := ofRule(k.gateway, RuleCacheMiss)
		if tt.want == "" {
			assert.Empty(t, got, name)
			continue
		}
		if !assert.Len(t, got, 1, name) {
			continue
		}
		i := got[0]
		assert.Equal(t, tt.want, fmt.Sprintf("%v %v %v", i.Details["cause"], i.Details["caused_by"], i.Details["changed"]), name)
		assert.Equal(t, []string{fmt.Sprint(missed)}, i.EvidenceCallIDs, name)
		assert.Equal(t, int64(tokens), i.WastedTokens, name)
	}

	// Only what is missing counts, from missedTokens on, and it cost more than a
	// read would have.
	k := cached(t, tokens)
	k.at = k.at.Add(time.Hour)
	k.read = tokens - missedTokens + 1
	k.say("three")
	assert.Empty(t, ofRule(k.gateway, RuleCacheMiss))
	k = cached(t, tokens)
	for range 2 {
		k.at = k.at.Add(time.Hour)
		k.read, k.write = 1000, 6000
		k.say("again")
		k.read, k.write = 7000, 0
		k.say("a hit")
	}
	got := ofRule(k.gateway, RuleCacheMiss)
	require.Len(t, got, 1, "one for each cause")
	assert.Equal(t, int64(2), got[0].Details["calls"])
	assert.Equal(t, []string{"3", "5"}, got[0].EvidenceCallIDs)
	assert.Equal(t, int64(9000+6000), got[0].WastedTokens)
	cost := func(record int, write, input float64) float64 {
		r := k.rows.records[record]
		all := float64(r.PromptTokens)*testPrice.CPIT + float64(r.CacheReadPromptTokens)*testPrice.CacheReadPT +
			float64(r.CacheWritePromptTokens)*testPrice.CacheWritePT + float64(r.ResponseTokens)*testPrice.CPT
		return float64(nanos(k.cost)) * (write*(testPrice.CacheWritePT-testPrice.CacheReadPT) + input*(testPrice.CPIT-testPrice.CacheReadPT)) / all
	}
	assert.InDelta(t, cost(2, 6000, 3000)+cost(4, 6000, 0), got[0].WastedCostNanos, 2)

	// The gateway redacts the conversation, not the small call the harness made
	// in between.
	for pause, want := range map[time.Duration]int{0: 0, time.Hour: 1} {
		k = cachedAs(t, tokens, redact("one", "secret"))
		conversation := k.received
		k.received, k.class = nil, models.RequestClassAuxiliary
		k.call(user("Write a title for: go"), assistant("Title"))
		k.received, k.class, k.at, k.read = conversation, "", k.at.Add(pause), 0
		k.say("three")
		got = ofRule(k.gateway, RuleCacheMiss)
		if assert.Len(t, got, want, pause) && want > 0 {
			assert.Equal(t, missExpired, got[0].Details["cause"])
		}
	}

	// A gateway that changes a message in another way for each call.
	stamped := func(do func(k *talk, n int)) *talk {
		k := newTalk(newGateway(t))
		k.system, k.cost = strings.Repeat("s", 20_000), 10000
		for n := range 5 {
			k.write = tokens + int64(n)*1000
			stamp := fmt.Sprint("stamp", n)
			k.sent[0], k.received = user(stamp), redact(stamp, "mangosteen")
			do(k, n)
			k.say(fmt.Sprint("more ", n))
		}
		return k
	}
	nothing := func(*talk, int) {}
	for name, k := range map[string]*talk{
		"in every call": stamped(nothing),
		"after a restart": stamped(func(k *talk, n int) {
			if n == 3 {
				k.restart(1)
			}
		}),
	} {
		got = ofRule(k.gateway, RuleCacheMiss)
		if assert.Len(t, got, 1, name) {
			assert.Equal(t, 2, got[0].RuleVersion)
			assert.Equal(t, map[string]any{"calls": int64(4), "cause": missChanged, "caused_by": byGateway, "changed": []string{"messages"}}, got[0].Details, name)
			assert.Equal(t, []string{"2", "3", "4", "5"}, got[0].EvidenceCallIDs, name)
			assert.Equal(t, int64(4*tokens+6000), got[0].WastedTokens, name, "what the call before left")
			assert.Positive(t, got[0].WastedCostNanos, name)
		}
	}
	// Claude Code asks for a suggestion after each answer.
	k = stamped(func(k *talk, n int) {
		if n > 0 {
			k.class, k.read, k.write = models.RequestClassAuxiliary, 0, 0
			k.call(append(k.sent[:len(k.sent)-1:len(k.sent)-1], user("Suggest a prompt"), assistant("Go on"))...)
			k.class, k.write = "", tokens+int64(n)*1000
		}
	})
	got = ofRule(k.gateway, RuleCacheMiss)
	require.Len(t, got, 1)
	assert.Subset(t, got[0].EvidenceCallIDs, []string{"3", "5", "7", "9"}, "the conversation's")
	assert.Equal(t, byGateway, got[0].Details["caused_by"])
	// The harness changes them as well, or the gateway also those that are new:
	// nothing is proven.
	assert.Empty(t, ofRule(stamped(func(k *talk, n int) {
		stamp := fmt.Sprint("stamp", n)
		k.received = redact(stamp, fmt.Sprint("harness", n))
	}).gateway, RuleCacheMiss))
	k = newTalk(newGateway(t))
	k.system, k.write = strings.Repeat("s", 20_000), tokens
	for n := range 4 {
		stamp, last := fmt.Sprint("[time ", n, "]"), len(k.sent)-1
		had := k.sent[last]
		k.sent[last], k.received = user(stamp), redact(stamp, had["content"].(string))
		k.say(fmt.Sprint("more ", n))
		k.sent[last] = had
	}
	assert.Empty(t, ofRule(k.gateway, RuleCacheMiss))
	l := rawLedger(stamped(nothing).arrived())
	l.keys = nil
	for _, i := range judge(l, noCheaper, rules) {
		assert.NotEqual(t, RuleCacheMiss, i.Rule, "without the key")
	}

	// The same messages again, redacted only now.
	k = cached(t, tokens)
	last := k.rows.calls[1]
	again := last
	again.ChainHash, again.ChainHashReceived = []byte("changed"), last.ChainHash
	before, c := &call{LedgerCall: &last}, &call{LedgerCall: &again}
	sent := slices.Repeat([]*block{{LedgerBlock: &models.LedgerBlock{ChainHash: again.ChainHash}}}, last.MessageBlocks)
	assert.True(t, gatewayChangedMessages(before, c, sent, testKey))
	assert.False(t, gatewayChangedMessages(before, c, sent[1:], testKey), "a message is missing")
	again.ChainHashReceived = []byte("the harness changed them too")
	assert.False(t, gatewayChangedMessages(before, c, sent, testKey))

	// Rows that do not fit together prove nothing, and cost no more than others.
	for name, change := range map[string]func(*sessionRows){
		"more messages than rows": func(rows *sessionRows) {
			for i := range rows.calls {
				if i > 0 {
					rows.calls[i].MessageBlocks = math.MaxInt32
				}
			}
		},
		"fewer messages than rows": func(rows *sessionRows) {
			for i := range rows.calls {
				rows.calls[i].MessageBlocks = 1
			}
		},
		"no messages": func(rows *sessionRows) {
			for i := range rows.calls {
				rows.calls[i].MessageBlocks = -1
			}
		},
		"short hashes received": func(rows *sessionRows) {
			for i := range rows.calls {
				rows.calls[i].ChainHashReceived = rows.calls[i].ChainHashReceived[:3]
			}
		},
		"short fingerprints": func(rows *sessionRows) {
			for i := range rows.blocks {
				rows.blocks[i].Fingerprint = rows.blocks[i].Fingerprint[:3]
			}
		},
	} {
		rows := stamped(nothing).arrived()
		change(&rows)
		l := rawLedger(rows)
		var start, end runtime.MemStats
		runtime.ReadMemStats(&start)
		found := cacheMisses(&judged{sessionLedger: l, until: time.Now().Add(time.Minute)})
		runtime.ReadMemStats(&end)
		assert.Empty(t, found, name)
		assert.Less(t, end.TotalAlloc-start.TotalAlloc, uint64(10<<20), name)
	}

	// A longer lifetime, and none that is known.
	k = cached(t, tokens)
	k.read = 0
	k.at = k.at.Add(30 * time.Minute)
	k.say("three")
	k.rows.calls[1].CacheMarkers = []contextledger.CacheMarker{{Part: contextledger.MarkerInStatic, TTLSeconds: 3600}}
	assert.Empty(t, ofRule(k.gateway, RuleCacheMiss))
	k.rows.calls[1].CacheMarkers = nil
	got = ofRule(k.gateway, RuleCacheMiss)
	require.Len(t, got, 1)
	assert.Equal(t, missMayExpired, got[0].Details["cause"])
}

// The roller has the keys of the installation.
func TestCacheMiss_StoredKey_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		sealed, err := secrets.EncryptValue(base64.StdEncoding.EncodeToString(testSecret))
		require.NoError(t, err)
		require.NoError(t, db.Save(&models.LedgerKey{ID: 1, SecretEncrypted: sealed, CreatedAt: h.at}).Error)
		k := newTalk(h.session("s"))
		k.system, k.cost, k.write = strings.Repeat("s", 20_000), 10000, 10_000
		for n := range 3 {
			stamp := fmt.Sprint("stamp", n)
			k.sent[0] = user(stamp)
			k.received = func(body string) string { return strings.Replace(body, stamp, "mangosteen", 1) }
			k.say("more")
		}
		h.put(k.rows)
		h.work()
		got := h.insights()
		require.Len(t, got, 1)
		assert.Equal(t, []any{RuleCacheMiss, 2, byGateway}, []any{got[0].Rule, got[0].RuleVersion, got[0].Details["caused_by"]})
		assert.Len(t, got[0].EvidenceCallIDs, 2)
	})
}

func TestMCPDefinitions(t *testing.T) {
	tool := func(name string, tokens int) obj {
		return obj{"name": name, "description": strings.Repeat("d", tokens)}
	}
	session := func(calls int, tools ...obj) *talk {
		k := newTalk(newGateway(t))
		k.cost, k.tools = 10000, tools
		k.step("mcp__used__a", "ok")
		for range calls - 1 {
			k.say("more")
		}
		return k
	}
	k := session(mcpCalls, tool("Read", 20_000), tool("mcp__used__a", 3000), tool("mcp__used__b", 1000), tool("mcp__never__a", 1000), tool("mcp__never__b", 1000), obj{"type": "mcp_toolset"})
	got := ofRule(k.gateway, RuleMCPTools)
	require.Len(t, got, 1)
	i := got[0]
	assert.Equal(t, "never", i.Details["server"])
	assert.Equal(t, []any{2, 2, int64(5)}, []any{i.Details["tools"], i.Details["unused_tools"], i.Details["calls"]})
	assert.Equal(t, i.Details["definition_tokens"], i.Details["unused_tokens"])
	assert.Equal(t, 5*i.Details["unused_tokens"].(int64), i.WastedTokens)
	assert.Greater(t, i.WastedTokens, int64(5*2000))
	assert.Positive(t, i.WastedCostNanos)
	assert.Len(t, i.EvidenceCallIDs, 5)

	assert.Empty(t, ofRule(session(mcpCalls-1, tool("mcp__never__a", 5000)).gateway, RuleMCPTools), "fewer calls")
	assert.Empty(t, ofRule(session(mcpCalls, tool("mcp__never__a", 1900)).gateway, RuleMCPTools), "smaller")
	assert.Empty(t, ofRule(session(mcpCalls, tool("mcp__used__a", 9000)).gateway, RuleMCPTools), "used")

	got = ofRule(session(mcpCalls, tool("mcp__used__a", mcpTokens)).gateway, RuleMCPTools)
	require.Len(t, got, 1, "very large ones, although they are used")
	assert.Equal(t, 0, got[0].Details["unused_tools"])
	assert.Zero(t, got[0].WastedTokens)
}

func TestTopModel(t *testing.T) {
	session := func(do func(k *talk, turn int)) *talk {
		k := newTalk(newGateway(t))
		k.cost, k.sent = 10000, nil
		for n := range smallTurns {
			k.turn = fmt.Sprint("p", n)
			do(k, n)
		}
		return k
	}
	ask := func(k *talk, question, answer string) {
		k.sent = append(k.sent, user(question))
		k.call(append(k.sent[:len(k.sent):len(k.sent)], assistant(answer))...)
		k.sent = append(k.sent, assistant(answer))
	}
	small := func(k *talk, _ int) { ask(k, "what?", "that") }
	got := ofRule(session(small).gateway, RuleTopModel)
	require.Len(t, got, 1)
	i := got[0]
	assert.Equal(t, []any{"m", int64(3), "USD"}, []any{i.Details["model"], i.Details["calls"], i.Details["currency"]})
	assert.InDelta(t, 3*float64(nanos(10000))/1e9, i.Details["cost"], 1e-9)
	assert.Positive(t, i.Details["tokens"])
	assert.Equal(t, []any{int64(0), int64(0), ""}, []any{i.WastedTokens, i.WastedCostNanos, i.Currency}, "no waste is claimed")
	assert.Equal(t, []string{"1", "2", "3"}, i.EvidenceCallIDs)

	assert.Len(t, ofRule(session(func(k *talk, n int) {
		small(k, n)
		k.class = models.RequestClassAuxiliary
		k.call(append(k.sent[:len(k.sent):len(k.sent)], user("suggest the next prompt"), assistant("x"))...)
		k.class = ""
	}).gateway, RuleTopModel), 1, "with a call of the harness's own in each turn")

	for name, do := range map[string]func(k *talk, turn int){
		"a tool":            func(k *talk, n int) { k.sent = append(k.sent, user("go")); k.step("Read", "x") },
		"two calls":         func(k *talk, n int) { small(k, n); small(k, n) },
		"a long question":   func(k *talk, _ int) { ask(k, strings.Repeat("q", smallInput), "that") },
		"a long answer":     func(k *talk, _ int) { ask(k, "what?", strings.Repeat("a", smallOutput)) },
		"a sub-agent":       func(k *talk, n int) { k.thread = "agent-1"; small(k, n) },
		"the harness's own": func(k *talk, n int) { k.class = models.RequestClassAuxiliary; small(k, n) },
		"two of them": func(k *talk, n int) {
			if small(k, n); n == 0 {
				small(k, n)
			}
		},
	} {
		assert.Empty(t, ofRule(session(do).gateway, RuleTopModel), name)
	}
	assert.Empty(t, insightsOf(session(small).gateway), "no cheaper model")
}

func TestCheaper_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		for _, p := range []models.ModelPrice{
			{Vendor: "a", ModelName: "top", CPIT: 9, CPT: 45, Currency: "USD"},
			{Vendor: "a", ModelName: "middle", CPIT: 3, CPT: 15, Currency: "USD"},
			{Vendor: "a", ModelName: "embeddings", CPIT: 0.1, Currency: "USD"},
			{Vendor: "a", ModelName: "euro", CPIT: 0.1, CPT: 0.1, Currency: "EUR"},
			{Vendor: "b", ModelName: "small", CPIT: 0.1, CPT: 0.1, Currency: "USD"},
		} {
			require.NoError(t, db.Create(&p).Error)
		}
		l, err := loadPriceList(t.Context(), db)
		require.NoError(t, err)
		for model, want := range map[string]bool{"top": true, "middle": false, "unknown": false} {
			assert.Equal(t, want, l.cheaper(l.of(&models.LLMChatRecord{Vendor: "a", Name: model})), model)
		}
	})
}
