package responses

import "encoding/json"

// The usage breakdowns only add detail to the totals. One of another shape
// than expected counts as not reported: failing the parse would lose the
// call's whole usage.

func (d *CompletionTokensDetails) UnmarshalJSON(b []byte) error {
	type plain CompletionTokensDetails
	*d = CompletionTokensDetails(lenient[plain](b))
	return nil
}

func (d *AnthropicOutputTokensDetails) UnmarshalJSON(b []byte) error {
	type plain AnthropicOutputTokensDetails
	*d = AnthropicOutputTokensDetails(lenient[plain](b))
	return nil
}

// lenient is b as a T, or the zero T when b is not one.
func lenient[T any](b []byte) T {
	var v, zero T
	if json.Unmarshal(b, &v) != nil {
		return zero
	}
	return v
}

// ReadableCount is true when the JSON value it was read from is a token
// count: neither absent, null nor of another type.
type ReadableCount bool

func (c *ReadableCount) UnmarshalJSON(b []byte) error {
	var n *int
	*c = json.Unmarshal(b, &n) == nil && n != nil
	return nil
}
