package otelsetup

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/resource"
)

func attrs(r *resource.Resource) map[attribute.Key]string {
	out := map[attribute.Key]string{}
	for _, kv := range r.Attributes() {
		out[kv.Key] = kv.Value.Emit()
	}
	return out
}

func TestResource(t *testing.T) {
	clearOTELEnv(t)
	r, err := Resource(context.Background(), Identity{Version: "2.4.0", InstanceID: "edge-1", Edition: Edition(true), Plane: PlaneEdge})
	if err != nil {
		t.Fatal(err)
	}
	want := map[attribute.Key]string{
		"service.name": ServiceNameMicrogateway, "service.version": "2.4.0", "service.instance.id": "edge-1",
		AttrEdition: EditionEnt, AttrPlane: PlaneEdge,
	}
	got := attrs(r)
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	if r.SchemaURL() != "" {
		t.Errorf("schema URL = %q, want schemaless", r.SchemaURL())
	}

	r, err = Resource(context.Background(), Identity{Edition: Edition(false), Plane: PlaneControl})
	if err != nil {
		t.Fatal(err)
	}
	got = attrs(r)
	if got["service.name"] != ServiceNameStudio || got[AttrEdition] != EditionCE || got[AttrPlane] != PlaneControl {
		t.Errorf("control-plane defaults: %v", got)
	}
	if _, ok := got["service.version"]; ok {
		t.Errorf("empty version was set: %v", got)
	}
}

// OTEL_RESOURCE_ATTRIBUTES and OTEL_SERVICE_NAME override the identity.
func TestResourceEnvOverrides(t *testing.T) {
	clearOTELEnv(t)
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "deployment.environment.name=prod,tyk.plane=custom,service.name=from-attrs")
	t.Setenv("OTEL_SERVICE_NAME", "from-service-name")
	r, err := Resource(context.Background(), Identity{ServiceName: "configured", Plane: PlaneControl})
	if err != nil {
		t.Fatal(err)
	}
	got := attrs(r)
	if got["service.name"] != "from-service-name" || got["deployment.environment.name"] != "prod" || got[AttrPlane] != "custom" {
		t.Errorf("env not honoured: %v", got)
	}
}

// The resource merges with resource.Default() (SDK schema URL), the
// Enterprise agent-trace resource (semconv 1.41.0 schema URL) and the env
// resource without a schema URL conflict, in either order.
func TestResourceMergesWithoutSchemaConflict(t *testing.T) {
	clearOTELEnv(t)
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "k=v")
	r, err := Resource(context.Background(), Identity{Plane: PlaneControl})
	if err != nil {
		t.Fatal(err)
	}
	others := map[string]*resource.Resource{
		"default":     resource.Default(),
		"environment": resource.Environment(),
		"agent trace": resource.NewWithAttributes("https://opentelemetry.io/schemas/1.41.0", attribute.String("service.name", "tyk-ai-studio")),
	}
	for name, o := range others {
		if _, err := resource.Merge(o, r); err != nil {
			t.Errorf("Merge(%s, ours): %v", name, err)
		}
		if _, err := resource.Merge(r, o); err != nil {
			t.Errorf("Merge(ours, %s): %v", name, err)
		}
	}
}
