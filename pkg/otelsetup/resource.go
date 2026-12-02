package otelsetup

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
)

// Resource attributes that tell planes and editions apart (epic design D3).
// They are Tyk attributes, not OpenTelemetry semantic conventions.
const (
	AttrEdition = attribute.Key("tyk.edition")
	AttrPlane   = attribute.Key("tyk.plane")
)

// Values of AttrEdition and AttrPlane.
const (
	EditionCE    = "ce"
	EditionEnt   = "ent"
	PlaneControl = "control"
	PlaneEdge    = "edge"
)

// Default service.name per plane. Core traces have always used these, so
// existing dashboards keep working; core metrics use the same names. Nodes
// are told apart by tyk.plane and service.instance.id.
const (
	ServiceNameStudio       = "tyk-ai-studio"
	ServiceNameMicrogateway = "tyk-microgateway"
)

// Identity describes the node whose telemetry is exported.
type Identity struct {
	// ServiceName defaults to the plane's (DefaultServiceName).
	ServiceName string
	Version     string
	// InstanceID is the Studio node ID or the microgateway's edge ID.
	InstanceID string
	Edition    string // EditionCE or EditionEnt
	Plane      string // PlaneControl or PlaneEdge
}

// DefaultServiceName is the service.name a plane uses unless configured.
func DefaultServiceName(plane string) string {
	if plane == PlaneEdge {
		return ServiceNameMicrogateway
	}
	return ServiceNameStudio
}

// Edition returns the AttrEdition value for a build.
func Edition(enterprise bool) string {
	if enterprise {
		return EditionEnt
	}
	return EditionCE
}

// Resource builds the resource every signal shares: service.name,
// service.version, service.instance.id, tyk.edition and tyk.plane, overridden
// by OTEL_RESOURCE_ATTRIBUTES and OTEL_SERVICE_NAME. Empty fields are left
// out.
//
// The resource is schemaless on purpose. resource.Merge refuses two different
// non-empty schema URLs, and the resources it meets carry different ones (the
// SDK's resource.Default(), the Enterprise agent-trace resource), so a
// schema URL here would make some merge fail. The semconv package is used
// for the stable service.* key names only.
func Resource(ctx context.Context, id Identity) (*resource.Resource, error) {
	name := id.ServiceName
	if name == "" {
		name = DefaultServiceName(id.Plane)
	}
	attrs := []attribute.KeyValue{semconv.ServiceName(name)}
	if id.Version != "" {
		attrs = append(attrs, semconv.ServiceVersion(id.Version))
	}
	if id.InstanceID != "" {
		attrs = append(attrs, semconv.ServiceInstanceID(id.InstanceID))
	}
	if id.Edition != "" {
		attrs = append(attrs, AttrEdition.String(id.Edition))
	}
	if id.Plane != "" {
		attrs = append(attrs, AttrPlane.String(id.Plane))
	}
	// Detectors are merged in order, so the environment wins.
	return resource.New(ctx, resource.WithAttributes(attrs...), resource.WithFromEnv())
}
