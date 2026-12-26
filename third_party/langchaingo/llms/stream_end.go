package llms

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// StreamCutOffError is the error a driver returns for a stream that stopped
// before the vendor's end marker, so a caller never takes the partial answer
// for a complete one. cause is the read error, or nil when the vendor closed
// the connection cleanly, which gives io.ErrUnexpectedEOF. When ctx is done
// the error always matches ctx.Err() with errors.Is, whichever read error the
// transport reported for it.
//
// Tyk: not in upstream.
func StreamCutOffError(ctx context.Context, cause error) error {
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(cause, ctxErr) {
		if cause == nil {
			cause = ctxErr
		} else {
			cause = fmt.Errorf("%w: %w", ctxErr, cause)
		}
	}
	if cause == nil {
		cause = io.ErrUnexpectedEOF
	}
	return fmt.Errorf("stream ended before the answer was complete: %w", cause)
}
