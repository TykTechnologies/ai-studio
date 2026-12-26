package googleai

// Tyk: not in upstream. Shared by googleai.go and vertex/vertex.go.

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

// StreamError is the error for a stream that the SDK's iterator ended with
// err, or without one (nil) before the finish reason arrived. A gRPC status
// does not match the context errors with errors.Is, and the server can report
// an expired deadline just before ctx itself does.
func StreamError(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil {
		err = llms.StreamCutOffError(ctx, err)
	} else if status.Code(err) == codes.DeadlineExceeded && !errors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("%w: %w", context.DeadlineExceeded, err)
	}
	return fmt.Errorf("error in stream mode: %w", err)
}
