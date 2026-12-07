package vertexVendor

import (
	"errors"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/googleai"
	"google.golang.org/api/option"
)

// ErrClientNoProjectLocation is returned for a Studio chat or embedder client
// whose endpoint is a URL naming no project and location: the client needs
// both to name the model it calls.
var ErrClientNoProjectLocation = errors.New("vertex endpoint is a URL that names no project and location; Studio Chat and embedders need them: set the endpoint to project:location or to a URL ending in /v1/projects/{project}/locations/{location}")

// clientConfig returns the project, location and client options with which a
// Studio chat or embedder client reaches a Vertex endpoint, the hosts the
// gateway routes use (UpstreamBaseURLFor):
//
//   - project:location: gRPC to the location's service host, which for
//     global (aiplatform.googleapis.com) and the multi-regions
//     (aiplatform.{us,eu}.rep.googleapis.com) differs from the
//     {location}-aiplatform.googleapis.com the SDK dials by default. The SDK
//     puts its own endpoint before the caller's options, so this one wins.
//   - a URL ending in [/v1]/projects/{p}/locations/{l}: REST to the URL's
//     base (it may be http and carry a path prefix, which gRPC cannot).
//
// A URL without a project and location is ErrClientNoProjectLocation.
func clientConfig(endpoint string) (project, location string, opts []googleai.Option, err error) {
	endpoint = strings.TrimSpace(endpoint)
	if strings.Contains(endpoint, "://") {
		base, project, location, err := ParseURLEndpoint(endpoint)
		if err != nil {
			return "", "", nil, err
		}
		if project == "" {
			return "", "", nil, ErrClientNoProjectLocation
		}
		return project, location, []googleai.Option{googleai.WithRest(), withEndpoint(base)}, nil
	}
	project, location, ok := ParseProjectLocation(endpoint)
	if !ok {
		return "", "", nil, ErrInvalidEndpoint
	}
	base, err := UpstreamBaseURLFor(endpoint)
	if err != nil {
		return "", "", nil, err
	}
	return project, location, []googleai.Option{withEndpoint(strings.TrimPrefix(base, "https://") + ":443")}, nil
}

// withEndpoint points the client at endpoint (host:port for gRPC, a base URL
// for REST).
func withEndpoint(endpoint string) googleai.Option {
	return func(o *googleai.Options) {
		o.ClientOptions = append(o.ClientOptions, option.WithEndpoint(endpoint))
	}
}
