package googleai

// Tyk: not in upstream.

import (
	"bytes"
	"encoding/json"

	"cloud.google.com/go/ai/generativelanguage/apiv1beta/generativelanguagepb"
)

var finishReasonFieldBytes = []byte(`"finishReason"`)

// nameUnknownFinishReasons replaces a finish reason that the SDK has no name
// for (PROHIBITED_CONTENT on Google AI, or one that Google adds later) with
// OTHER, in one generateContent response object. The SDK drops such a name,
// and a stream without a finish reason counts as cut off. Reasons sent as
// numbers stay as they are: the SDK keeps numbers it does not know. known is
// the SDK's enum, nil for the Google AI one.
func nameUnknownFinishReasons(chunk []byte, known map[string]int32) []byte {
	if !bytes.Contains(chunk, finishReasonFieldBytes) {
		return chunk
	}
	if known == nil {
		known = generativelanguagepb.Candidate_FinishReason_value
	}
	unknown := func(reason any) bool {
		name, ok := reason.(string)
		if !ok || name == "" {
			return false
		}
		_, ok = known[name]
		return !ok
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
		found = found || unknown(c.FinishReason)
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
		if candidate, ok := c.(map[string]any); ok && unknown(candidate["finishReason"]) {
			candidate["finishReason"] = "OTHER"
		}
	}
	out, err := json.Marshal(resp)
	if err != nil {
		return chunk
	}
	return out
}
