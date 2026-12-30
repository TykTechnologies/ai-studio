package vcsspan

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/otel/attribute"

	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
)

func TestAttributes(t *testing.T) {
	const shop = "https://github.com/acme/shop"
	url := attribute.String("vcs.repository.url.full", shop)
	for name, c := range map[string]struct {
		ref  vcsref.Reference
		want []attribute.KeyValue
	}{
		"both":                  {vcsref.Reference{Type: "git", Repository: shop, Revision: "a1/b:c.d (main)"}, []attribute.KeyValue{url, attribute.String("vcs.ref.head.revision", "a1/b:c.d (main)")}},
		"no revision":           {vcsref.Reference{Repository: shop}, []attribute.KeyValue{url}},
		"none":                  {vcsref.Reference{}, nil},
		"only a revision":       {vcsref.Reference{Revision: "a1"}, nil},
		"not clean":             {vcsref.Reference{Repository: "https://ci:secret@github.com/acme/shop", Revision: "a1"}, nil},
		"a revision too long":   {vcsref.Reference{Repository: shop, Revision: strings.Repeat("a", 256)}, []attribute.KeyValue{url}},
		"a revision of 2 lines": {vcsref.Reference{Repository: shop, Revision: "a\nb"}, []attribute.KeyValue{url}},
	} {
		assert.Equal(t, c.want, Attributes(c.ref), name)
	}
}
