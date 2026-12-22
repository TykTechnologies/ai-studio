package compress

import (
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/pkg/costmodel"
	"github.com/TykTechnologies/midsommar/v2/pkg/promptcompress/config"
)

// Rewrite is the compression of requests in format under policy, for
// costmodel.Project. cfg is the config the policy was resolved from: its
// max_body_bytes and lossy_with_request_filters decide too what is
// compressed. requestFilters says that the LLM has request filters, or that
// this is not known; the lossy levels stay off for one unless cfg allows
// them, as in the plugin.
//
// A body the policy does not change or cannot read stays
// as it is; one whose rewrite failed the post-check is an error. The external
// engine is not run: for a policy with Engine set, a caller must say that the
// engine's savings are missing.
func (c *Compressor) Rewrite(format string, cfg *config.Config, policy *config.Policy, requestFilters bool) costmodel.Rewrite {
	return func(body []byte) ([]byte, error) {
		return rewritten(c.Compress(Input{
			Format: format, Body: body, Policy: policy,
			MaxBodyBytes: cfg.MaxBodyBytes,
			CapLossy:     requestFilters && !cfg.LossyWithRequestFilters,
		}))
	}
}

func rewritten(body []byte, rep Report) ([]byte, error) {
	if rep.Outcome == OutcomeRejected {
		return nil, fmt.Errorf("compress: %s", rep.Reason)
	}
	return body, nil
}
