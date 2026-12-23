package googleai

import (
	"context"
	"errors"

	"google.golang.org/api/option"
	"google.golang.org/api/option/internaloption"
	gtransport "google.golang.org/api/transport/grpc"
	"google.golang.org/grpc"
)

// Tyk: genai.NewClient always opens a gRPC connection for the cached content
// API, and genai.Client.Close does not close it (generative-ai-go v0.20.1, the
// last release). Every client left that connection and its goroutines behind
// for the life of the process. Only CachingHelper uses that API, and nothing
// here uses CachingHelper: its calls now fail with errNoCacheConn.
// withoutCacheConn gives genai a connection that never dials instead; its
// other clients use REST and ignore it.
//
// genai hands the same options to all its clients, and their settings check
// refuses a gRPC pool next to an HTTP client, so the check is skipped. It also
// refuses contradictory settings: two kinds of credentials, or an HTTP client
// together with settings only a built-in client would use. Nothing is lost
// here. When New builds the HTTP client (an API key, or thought signatures),
// the caller's options have passed the same check there. With the caller's own
// HTTP client (WithHTTPClient), that client sends every request and the other
// settings, except the endpoint, have no effect.
func withoutCacheConn(opts []option.ClientOption) []option.ClientOption {
	out := make([]option.ClientOption, 0, len(opts)+2)
	out = append(out, opts...)
	return append(out, gtransport.WithConnPool(noConn{}), internaloption.SkipDialSettingsValidation())
}

var errNoCacheConn = errors.New("googleai: the cached content API is not available")

// noConn is a gRPC connection pool without a connection.
type noConn struct{}

func (noConn) Conn() *grpc.ClientConn { return nil }
func (noConn) Num() int               { return 0 }
func (noConn) Close() error           { return nil }

func (noConn) Invoke(context.Context, string, any, any, ...grpc.CallOption) error {
	return errNoCacheConn
}

func (noConn) NewStream(context.Context, *grpc.StreamDesc, string, ...grpc.CallOption) (grpc.ClientStream, error) {
	return nil, errNoCacheConn
}
