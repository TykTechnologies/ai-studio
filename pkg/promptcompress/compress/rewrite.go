package compress

import (
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/pkg/costmodel"
	"github.com/TykTechnologies/midsommar/v2/pkg/promptcompress/config"
)

// Rewrite is the compression of requests in format under policy, for
// costmodel.Project. A body the policy does not change or cannot read stays
// as it is; one whose rewrite failed the post-check is an error. The external
// engine is not run: for a policy with Engine set, a caller must say that the
// engine's savings are missing.
func (c *Compressor) Rewrite(format string, policy *config.Policy) costmodel.Rewrite {
	return func(body []byte) ([]byte, error) {
		return rewritten(c.Compress(Input{Format: format, Body: body, Policy: policy}))
	}
}

func rewritten(body []byte, rep Report) ([]byte, error) {
	if rep.Outcome == OutcomeRejected {
		return nil, fmt.Errorf("compress: %s", rep.Reason)
	}
	return body, nil
}
