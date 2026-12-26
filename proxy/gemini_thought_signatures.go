package proxy

import (
	"bytes"
	"io"
	"net/http"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/googleai"
)

// Gemini 3 thought signatures on the /ai and /v1 bridges.
//
// A Gemini 3 model returns a thoughtSignature on its functionCall parts and
// refuses the next turn (400) when those parts come back without it. The Google
// AI client the bridge drives has no field for it and drops it, so the loopback
// transport carries it past the client: on the response it moves each
// functionCall part's thoughtSignature into the call's args under
// googleai.ThoughtSignatureArg, where the langchaingo driver moves it into the
// tool call's ID (an OpenAI-shaped client echoes tool calls back unchanged); on
// the next request the driver puts it back in the args and the transport
// restores it on the part. When a turn's first call has no signature to
// restore, it is sent with Google's placeholder instead, so the request is
// never refused for it. The reserved args key never reaches the caller,
// /llm/ or the API.
//
// The JSON rewriting lives in the langchaingo fork
// (third_party/langchaingo/llms/googleai/thought_signature_json.go), which
// Studio Chat's Gemini clients use too; these are the proxy's names for it.

// placeholderThoughtSignature is Google's documented stand-in for a signature
// that cannot be recovered (googleai.PlaceholderThoughtSignature).
const placeholderThoughtSignature = googleai.PlaceholderThoughtSignature

// maxCarriedObject bounds one buffered response object
// (googleai.MaxCarriedObject).
const maxCarriedObject = googleai.MaxCarriedObject

// restoreThoughtSignatures puts the thought signatures back on a Gemini
// generateContent request body (googleai.RestoreThoughtSignaturesJSON).
func restoreThoughtSignatures(body []byte) []byte {
	return googleai.RestoreThoughtSignaturesJSON(body)
}

// placeholderAllowed reports whether a model gets the placeholder
// (googleai.PlaceholderAllowed).
func placeholderAllowed(model string) bool {
	return googleai.PlaceholderAllowed(model)
}

// newSignatureCarrier carries the thought signatures of a response body as
// it streams (googleai.NewSignatureCarrier). thoughts, when set, records each
// object's thinking tokens (observe handles a nil receiver). safetyStops are
// the vendor's (geminiSafetyStops).
func newSignatureCarrier(body io.ReadCloser, thoughts *geminiThoughts, safetyStops map[string]bool) io.ReadCloser {
	return googleai.NewSignatureCarrier(body, thoughts.observe, safetyStops)
}

// withThoughtSignaturesRestored rewrites req's body with
// restoreThoughtSignatures.
func withThoughtSignaturesRestored(req *http.Request) error {
	if req.Body == nil || req.Body == http.NoBody {
		return nil
	}
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return err
	}
	body = restoreThoughtSignatures(body)
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return nil
}
