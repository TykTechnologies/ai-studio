package requestformat

import (
	"encoding/json"
	"testing"
)

func TestGeminiFinishReason(t *testing.T) {
	for in, want := range map[string]GeminiFinishReason{
		`"STOP"`: "STOP", `"MODEL_ARMOR"`: "MODEL_ARMOR", `1`: "STOP", `2`: "MAX_TOKENS", `3`: "SAFETY", `4`: "RECITATION", `5`: "OTHER",
		`7`: "7", // BLOCKLIST on Google AI, PROHIBITED_CONTENT on Vertex
		`0`: "", `"FINISH_REASON_UNSPECIFIED"`: "", `""`: "", `null`: "", `{"a":1}`: "", `true`: "",
	} {
		c := struct {
			Reason GeminiFinishReason `json:"finishReason"`
			After  string             `json:"after"`
		}{Reason: "old"}
		if err := json.Unmarshal([]byte(`{"finishReason":`+in+`,"after":"read"}`), &c); err != nil || c.Reason != want || c.After != "read" {
			t.Errorf("%s: got %+v (%v), want %q", in, c, err, want)
		}
	}
}
