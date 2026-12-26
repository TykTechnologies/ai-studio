package googleai

// Tyk: not in upstream.

import (
	"bytes"
	"encoding/json"
	"fmt"

	"cloud.google.com/go/ai/generativelanguage/apiv1beta/generativelanguagepb"
	"github.com/google/generative-ai-go/genai"
)

var finishReasonFieldBytes = []byte(`"finishReason"`)

// safetyStopNumber stands for a safety stop on its way through the SDK, which
// turns SAFETY into an error, without the answer's text and usage, and keeps a
// number it does not know. Google numbers its reasons from 0 up.
const safetyStopNumber = 1 << 20

// stopReason is a finish reason's name in a ContentChoice.
func stopReason(reason genai.FinishReason) string {
	if reason == safetyStopNumber {
		reason = genai.FinishReasonSafety
	}
	return reason.String()
}

// nameUnknownFinishReasons replaces a finish reason that the SDK has no name
// for (PROHIBITED_CONTENT on Google AI, or one that Google adds later) with
// OTHER, in one generateContent response object. The SDK drops such a name,
// and a stream without a finish reason counts as cut off. Reasons sent as
// numbers stay as they are: the SDK keeps numbers it does not know. known is
// the SDK's enum, nil for the Google AI one. A reason in safetyStops (see
// NewSignatureCarrier) becomes safetyStopNumber instead.
func nameUnknownFinishReasons(chunk []byte, known map[string]int32, safetyStops map[string]bool) []byte {
	if !bytes.Contains(chunk, finishReasonFieldBytes) {
		return chunk
	}
	if known == nil {
		known = generativelanguagepb.Candidate_FinishReason_value
	}
	// replace is what to send the SDK for reason, nil to leave it.
	replace := func(reason any) any {
		switch reason.(type) {
		case string, float64, json.Number:
			if safetyStops[fmt.Sprint(reason)] {
				return safetyStopNumber
			}
		}
		name, ok := reason.(string)
		if !ok || name == "" {
			return nil
		}
		if _, ok = known[name]; !ok {
			return "OTHER"
		}
		return nil
	}

	// Nearly every reason is known: look before decoding all of the object.
	var peek struct {
		Candidates []struct {
			FinishReason any `json:"finishReason"`
		} `json:"candidates"`
	}
	if json.Unmarshal(chunk, &peek) != nil {
		return chunk
	}
	found := false
	for _, c := range peek.Candidates {
		found = found || replace(c.FinishReason) != nil
	}
	if !found {
		return chunk
	}

	var resp map[string]any
	if err := decodeJSONNumbers(chunk, &resp); err != nil {
		return chunk
	}
	candidates, _ := resp["candidates"].([]any)
	for _, c := range candidates {
		if candidate, ok := c.(map[string]any); ok {
			if to := replace(candidate["finishReason"]); to != nil {
				candidate["finishReason"] = to
			}
		}
	}
	out, err := json.Marshal(resp)
	if err != nil {
		return chunk
	}
	return out
}
