package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	ledgercapture "github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
)

var ledgerSession = []string{"X-Tyk-Session-Id", "mine"}

// noLedgerHopsLeft: nothing of a bridged call outlives it.
func noLedgerHopsLeft(t *testing.T) {
	t.Helper()
	assert.Eventually(t, func() bool {
		left := 0
		ledgerHops.Range(func(any, any) bool { left++; return true })
		return left == 0
	}, 10*time.Second, time.Millisecond)
}

func ledgerTokens(c models.LedgerCall) []int64 {
	return []int64{c.UncachedTokens, c.CacheReadTokens, c.CacheWriteTokens, c.OutputTokens}
}

func ledgerText(e *ledgercapture.Entry, output bool) string {
	var b strings.Builder
	for _, block := range e.Blocks {
		if (block.Part == contextledger.PartOutput) == output {
			b.WriteString(block.Content.Body)
		}
	}
	return b.String()
}

// Each bridge writes one row a call: the bodies as the caller sent and got
// them, with the vendor's tokens.
func TestLedger_BedrockBridges(t *testing.T) {
	for _, b := range bedrockBridges {
		t.Run(b.name, func(t *testing.T) {
			h, _ := converseHarness(t, false)
			rows := ledgerRows(t, h)
			resp, body := b.post(h, claudeCodeHeaders...)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			waitForLogs(t, h, 1) // a Bedrock stream's analytics are no analyzer of the proxy's
			entries := rows()
			require.Len(t, entries, 1)
			call := entries[0].Call
			assert.Equal(t, h.primary.ID, call.LLMID)
			assert.Equal(t, h.app.ID, call.AppID)
			assert.Equal(t, "anthropic.claude-3", call.Model)
			assert.Equal(t, string(models.BEDROCK), call.Vendor)
			assert.Equal(t, callSession, call.SessionID)
			assert.Equal(t, ledgerAgent, call.ThreadID)
			assert.Equal(t, callTurn, call.TurnID)
			assert.Equal(t, resp.Header.Get(requestid.Header), call.RequestID)
			assert.Nil(t, call.ChainHashReceived)
			format := contextledger.FormatOpenAI
			if b.anthropic {
				format = contextledger.FormatAnthropic
			}
			assert.Equal(t, format, call.WireFormat)
			assert.Contains(t, ledgerText(entries[0], false), "hi")
			if b.stream {
				assert.Equal(t, []int64{10, 0, 0, 5}, ledgerTokens(call))
				assert.Contains(t, ledgerText(entries[0], true), "Sure. ")
				assert.Contains(t, ledgerText(entries[0], true), `"to"`, "the tool call")
			} else {
				assert.Equal(t, []int64{11, 3, 2, 7}, ledgerTokens(call))
				assert.Equal(t, "Hello from Bedrock", ledgerText(entries[0], true))
			}
			noLedgerHopsLeft(t)
		})
	}
}

const bridgedClaude = `{"model":"claude-x","messages":[{"role":"user","content":"MASKME please"}]}`

var bridgedClaudeBodies = map[string]string{"buffered": bridgedClaude, "streamed": `{"stream":true,` + bridgedClaude[1:]}

func TestLedger_DriverBridge(t *testing.T) {
	for name, body := range bridgedClaudeBodies {
		t.Run(name, func(t *testing.T) {
			h := ledgerHarness(t, serveClaude("hello"))
			rows := ledgerRows(t, h)
			resp, got := h.post("/ai/primary/v1/chat/completions", body, ledgerSession...)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
			entries := rows()
			require.Len(t, entries, 1)
			assert.Equal(t, contextledger.FormatOpenAI, entries[0].Call.WireFormat)
			assert.Equal(t, "mine", entries[0].Call.SessionID)
			assert.Equal(t, "claude-x", entries[0].Call.Model)
			assert.Equal(t, []int64{6, 40, 20, 5}, ledgerTokens(entries[0].Call))
			assert.Equal(t, "MASKME please", ledgerText(entries[0], false))
			assert.Equal(t, "hello", ledgerText(entries[0], true))
			noLedgerHopsLeft(t)
		})
	}
}

// After a failover the row has the LLM that answered and only its tokens.
func TestLedger_BridgeFailover(t *testing.T) {
	for name, body := range bridgedClaudeBodies {
		t.Run(name, func(t *testing.T) {
			h := newFailoverHarness(t, serveStatus(503), serveClaude("hello"), func(primary, fallback *models.LLM) {
				fallback.Vendor, fallback.DefaultModel = models.ANTHROPIC, "claude-x"
				primary.Failover.Targets[0].Model = "claude-x"
			})
			checkFailoverRow(t, h, body)
		})
		t.Run(name+" from Bedrock", func(t *testing.T) {
			v := &converseVendor{t: t}
			v.fail(http.StatusServiceUnavailable, `{"message":"down"}`)
			h := newFailoverHarness(t, v.serve, serveClaude("hello"), func(primary, fallback *models.LLM) {
				fallback.Vendor, fallback.DefaultModel = models.ANTHROPIC, "claude-x"
				primary.Failover.Targets[0].Model = "claude-x"
				primary.Vendor, primary.DefaultModel = models.BEDROCK, "anthropic.claude-3"
				primary.Metadata = models.JSONMap{"aws_access_key_id": "AKIDTEST", "aws_secret_access_key": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "aws_region": "us-east-1"}
			})
			checkFailoverRow(t, h, body)
		})
	}
	t.Run("to Bedrock", func(t *testing.T) {
		v := &converseVendor{t: t, stream: bedrockStream(t, "Sure. ", `{"to":"x"}`)}
		h := newFailoverHarness(t, serveStatus(503), v.serve, func(primary, fallback *models.LLM) {
			fallback.Vendor, fallback.DefaultModel = models.BEDROCK, "anthropic.claude-3"
			fallback.Metadata = models.JSONMap{"aws_access_key_id": "AKIDTEST", "aws_secret_access_key": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "aws_region": "us-east-1"}
			primary.Failover.Targets[0].Model = "anthropic.claude-3"
		})
		rows := ledgerRows(t, h)
		for _, body := range bridgedClaudeBodies {
			resp, got := h.post("/ai/primary/v1/chat/completions", body, ledgerSession...)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
		}
		waitForLogs(t, h, 4) // with the failed attempts
		entries := rows()
		require.Len(t, entries, 2, "one a call")
		for _, e := range entries {
			assert.Equal(t, h.fallback.ID, e.Call.LLMID)
			assert.Equal(t, "anthropic.claude-3", e.Call.Model)
		}
	})
}

func checkFailoverRow(t *testing.T, h *failoverHarness, body string) {
	t.Helper()
	rows := ledgerRows(t, h)
	resp, got := h.post("/ai/primary/v1/chat/completions", body, ledgerSession...)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
	entries := rows()
	require.Len(t, entries, 1)
	assert.Equal(t, h.fallback.ID, entries[0].Call.LLMID)
	assert.Equal(t, "claude-x", entries[0].Call.Model)
	assert.Equal(t, []int64{6, 40, 20, 5}, ledgerTokens(entries[0].Call))
	assert.Equal(t, "hello", ledgerText(entries[0], true))
	noLedgerHopsLeft(t)
}

// A filter on the hop changes the translated body: the caller's body is not
// what the vendor got, so the call is not covered.
func TestLedger_BridgeMasked(t *testing.T) {
	metrics.Init()
	for name, body := range bridgedClaudeBodies {
		t.Run(name, func(t *testing.T) {
			h := ledgerHarness(t, serveClaude("hello"), maskFilter())
			rows := ledgerRows(t, h)
			before := scrapeMetric(t, "aistudio_ledger_calls_total", "outcome", "not_covered")
			resp, got := h.post("/ai/primary/v1/chat/completions", body, ledgerSession...)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
			assert.Empty(t, rows())
			assert.Equal(t, 1.0, scrapeMetric(t, "aistudio_ledger_calls_total", "outcome", "not_covered")-before)
		})
	}
	for _, b := range bedrockBridges {
		t.Run(b.name, func(t *testing.T) {
			h, v := converseHarness(t, false, maskFilter())
			rows := ledgerRows(t, h)
			b.body = strings.Replace(b.body, `"hi"`, `"MASKME"`, 1)
			resp, got := b.post(h, claudeCodeHeaders...)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
			require.Contains(t, string(v.calls()[0].Body), "[masked]")
			waitForLogs(t, h, 1)
			assert.Empty(t, rows())
		})
	}
}

// Calls that failed, broke, were blocked, or have no session or no usage of the
// vendor leave no row, and nothing in memory.
func TestLedger_BridgeNoRow(t *testing.T) {
	noUsage := bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"})
	noUsage = append(noUsage, bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": "Once upon a time"}})...)
	noUsage = append(noUsage, bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"})...)
	for _, b := range bedrockBridges {
		for name, prepare := range map[string]func(*converseVendor) (headers []string){
			"no session": func(*converseVendor) []string { return nil },
			"error": func(v *converseVendor) []string {
				v.fail(http.StatusBadRequest, `{"message":"no"}`)
				return claudeCodeHeaders
			},
			"broken": func(v *converseVendor) []string {
				v.broken = brokenStream("application/vnd.amazon.eventstream", v.stream[:len(v.stream)/2])
				return claudeCodeHeaders
			},
			"estimated": func(v *converseVendor) []string {
				v.stream = noUsage
				return claudeCodeHeaders
			},
		} {
			if !b.stream && (name == "broken" || name == "estimated") {
				continue
			}
			t.Run(b.name+" "+name, func(t *testing.T) {
				h, v := converseHarness(t, false)
				headers := prepare(v)
				rows := ledgerRows(t, h)
				b.post(h, headers...)
				waitForLogs(t, h, 1)
				assert.Empty(t, rows())
				noLedgerHopsLeft(t)
			})
		}
	}
	for name, body := range bridgedClaudeBodies {
		t.Run("blocked "+name, func(t *testing.T) {
			h := ledgerHarness(t, serveClaude("FORBIDDEN text"), forbiddenResponseGuardrail())
			rows := ledgerRows(t, h)
			_, got := h.post("/ai/primary/v1/chat/completions", body, ledgerSession...)
			require.NotContains(t, string(got), "FORBIDDEN text")
			assert.Empty(t, rows())
			noLedgerHopsLeft(t)
		})
	}
	t.Run("legacy text completion", func(t *testing.T) {
		metrics.Init()
		h := ledgerHarness(t, serveClaude("This is a test!"))
		rows := ledgerRows(t, h)
		before := scrapeMetric(t, "aistudio_ledger_calls_total", "outcome", "not_covered")
		resp, got := h.post("/ai/primary/v1/completions", legacyCompletionBody, ledgerSession...)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
		require.Contains(t, string(got), "This is a test!")
		assert.Empty(t, rows())
		assert.Equal(t, before, scrapeMetric(t, "aistudio_ledger_calls_total", "outcome", "not_covered"), "not a call the ledger is for")
		noLedgerHopsLeft(t)
	})
}

// A caller that leaves while the vendor answers leaves nothing behind.
func TestLedger_BridgeCallerLeaves(t *testing.T) {
	for name, body := range bridgedClaudeBodies {
		t.Run(name, func(t *testing.T) {
			started := make(chan struct{})
			h := ledgerHarness(t, func(_ http.ResponseWriter, r *http.Request) {
				buf := make([]byte, 1<<16)
				for { // the server sees a client leave only once the body is read
					if _, err := r.Body.Read(buf); err != nil {
						break
					}
				}
				close(started)
				<-r.Context().Done()
			})
			rows := ledgerRows(t, h)
			ctx, cancel := context.WithCancel(context.Background())
			go func() { <-started; cancel() }()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+"/ai/primary/v1/chat/completions", strings.NewReader(body))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+h.apiKey)
			req.Header.Set("X-Tyk-Session-Id", "mine")
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				_ = resp.Body.Close()
			}
			assert.Empty(t, rows())
			noLedgerHopsLeft(t)
		})
	}
}

// The two halves come in either order and make one call.
func TestLedgerHop_JoinsOnce(t *testing.T) {
	for name, order := range map[string]string{"hop first": "as", "bridge first": "sa", "hop twice": "asa"} {
		t.Run(name, func(t *testing.T) {
			hop, calls := &ledgerHop{}, 0
			for _, half := range order {
				if half == 'a' {
					hop.answered(ledgerAnswer{llmID: 7})
				} else {
					hop.served(func(a ledgerAnswer) { calls++; assert.Equal(t, uint(7), a.llmID) })
				}
			}
			assert.Equal(t, 1, calls)
		})
	}
}

// A caller can't name a hop: the header counts only with the hop token, and no
// vendor sees it.
func TestLedgerHop_Header(t *testing.T) {
	h, v := converseHarness(t, false)
	rows := ledgerRows(t, h)
	hop := &ledgerHop{}
	hop.served(func(ledgerAnswer) { t.Error("a caller reached another call's hop") })
	ledgerHops.Store("forged", hop)
	t.Cleanup(func() { ledgerHops.Delete("forged") })
	resp, body := h.post("/ai/primary/v1/chat/completions", bedrockBridges[0].body, append([]string{hdrInternalLedger, "forged"}, claudeCodeHeaders...)...)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	resp, body = h.postBedrock("/llm/call/primary/model/anthropic.claude-3/converse", richConverse)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.Len(t, rows(), 1)
	for _, c := range v.calls() {
		assert.Empty(t, c.Headers.Get(hdrInternalLedger))
	}
}

// The tee keeps a stream only for a session, and not without a bound.
func TestLedgerTee(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	session := r.WithContext(authidentity.With(r.Context(), &authidentity.Identity{IdentityContext: authidentity.IdentityContext{SessionID: "s"}}))
	_, tee := teeForLedger(w, session)
	assert.Nil(t, tee, "no ledger")
	assert.Nil(t, tee.written())

	ledgerRows(t, ledgerHarness(t, serveClaude("hello")))
	_, tee = teeForLedger(w, r)
	assert.Nil(t, tee, "no session")
	out, tee := teeForLedger(w, session)
	chunk := make([]byte, maxLedgerStream)
	for range 3 {
		_, err := out.Write(chunk)
		require.NoError(t, err)
	}
	assert.Len(t, tee.written(), 2*maxLedgerStream, "one write past the bound, then no more")
	assert.Equal(t, 3*maxLedgerStream, w.Body.Len())
}
