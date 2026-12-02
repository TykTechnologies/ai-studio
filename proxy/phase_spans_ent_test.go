//go:build enterprise

package proxy

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
)

// Script filters run in the Enterprise Edition only.

// A blocking filter marks the filters span blocked, by the filter's name,
// with status Unset: a policy block is not an error.
func TestPhaseSpans_FilterBlockIsMarkedBlocked(t *testing.T) {
	rec := withSpanRecorder(t)
	h := phaseHarness(t, nil)

	resp, body := h.post("/llm/rest/primary/v1/chat/completions",
		`{"model":"gpt-4o","messages":[{"role":"user","content":"forbidden `+phaseSecret+`"}]}`, "traceparent", phaseInbound)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, "%s", body)

	spans := phaseSpans(t, rec, "chat gpt-4o")
	f := spans[spanFilters]
	require.NotNil(t, f, "spans: %v", spanNames(spans))
	assert.Equal(t, codes.Unset, f.Status().Code)
	assert.Equal(t, outcomeBlocked, phaseAttr(f, attrOutcome))
	assert.Equal(t, "no-forbidden", phaseAttr(f, attrBlockReason))
	assert.Equal(t, codes.Unset, spans[spanAuth].Status().Code)
	assert.Empty(t, h.primaryVendor.calls())
	noContent(t, spans)
}
