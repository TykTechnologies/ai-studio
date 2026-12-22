package googleaiVendor

import (
	"errors"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/requestformat"
)

// ErrInteractionsUnsupported refuses a call to Google's Interactions API. The
// gateway does not read the usage its answers report, so the call would be
// recorded with no tokens and count towards no budget.
var ErrInteractionsUnsupported = errors.New("Google's Interactions API (/interactions) is not supported by the gateway, because its usage cannot be metered; " +
	"use generateContent or streamGenerateContent instead")

// CheckInteractionsPath returns ErrInteractionsUnsupported if path, a decoded
// request path with or without its /llm/{mode}/{slug} prefix, is under the
// interactions collection of the Gemini API or of Vertex AI.
func CheckInteractionsPath(path string) error {
	if _, _, rest, ok := requestformat.SplitNativePath(path); ok {
		path = rest // a slug may read "interactions"
	}
	prev := ""
	for _, seg := range strings.Split(path, "/") {
		if seg == "" {
			continue
		}
		seg, _, _ = strings.Cut(strings.ToLower(seg), ":")
		// After one of these it is the name of a project or a model.
		if seg == "interactions" && prev != "projects" && prev != "models" && prev != "tunedmodels" {
			return ErrInteractionsUnsupported
		}
		prev = seg
	}
	return nil
}
