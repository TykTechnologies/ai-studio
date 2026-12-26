package requestformat

import "encoding/json"

// GeminiFinishReason is a Gemini candidate's finishReason. Google AI and Vertex
// send it by name, or as a number to clients that ask for enums as numbers, as
// Google's SDKs do. It is empty while the candidate has not finished: no
// reason, or the unspecified one.
type GeminiFinishReason string

// geminiFinishReasons are the numbers that mean the same on Google AI and
// Vertex. From 6 on the two differ, so those stay numbers.
var geminiFinishReasons = map[string]GeminiFinishReason{
	"0": "",
	"1": "STOP",
	"2": "MAX_TOKENS",
	"3": "SAFETY",
	"4": "RECITATION",
	"5": "OTHER",
}

// UnmarshalJSON never fails: a value of another type is no finish reason, and
// must not cost the reader the rest of the response.
func (r *GeminiFinishReason) UnmarshalJSON(data []byte) error {
	*r = ""
	var name string
	if json.Unmarshal(data, &name) == nil {
		if name != "FINISH_REASON_UNSPECIFIED" {
			*r = GeminiFinishReason(name)
		}
		return nil
	}
	var n json.Number
	if json.Unmarshal(data, &n) == nil {
		known, ok := geminiFinishReasons[n.String()]
		if !ok {
			known = GeminiFinishReason(n.String())
		}
		*r = known
	}
	return nil
}
