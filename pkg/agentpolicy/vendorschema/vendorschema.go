// Package vendorschema holds pinned copies of the JSON Schemas that the
// vendors of coding agents publish for their settings files, and validates
// documents against them. Nothing here uses the network: `make
// agent-schemas-drift` compares the copies with upstream.
//
// Each directory keeps the vendor's LICENSE (and NOTICE) next to schema.json;
// sources.json says where a copy came from. The copies are never edited.
package vendorschema

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/xeipuuv/gojsonschema"
)

// IDs of the pinned schemas.
const (
	ClaudeCode = "claude-code" // settings.json, managed-settings.json and served settings
	Codex      = "codex"       // config.toml; no schema is published for requirements.toml
	OpenCode   = "opencode"    // opencode.json
)

//go:embed sources.json */schema.json
var files embed.FS

// ValidationError is a document that a vendor's schema does not accept.
type ValidationError struct {
	Schema   string
	Problems []string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("not valid for the pinned %s schema: %s", e.Schema, strings.Join(e.Problems, "; "))
}

// Validate checks a JSON document against the schema id.
//
// A top-level setting the schema does not have is refused even if the schema
// is open, because there it would hide a misspelled one. Vendors publish
// schemas late, so unpublished lists the settings that are known to work
// anyway; one the schema has by now is refused too, so that the list does not
// outlive its reason.
func Validate(id string, doc []byte, unpublished []string) error {
	s, err := load(id)
	if err != nil {
		return err
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(doc, &settings); err != nil {
		return fmt.Errorf("a settings document must be a JSON object: %w", err)
	}
	e := &ValidationError{Schema: id}
	for _, k := range unpublished {
		if s.settings[k] {
			e.Problems = append(e.Problems, fmt.Sprintf("%s: listed as unpublished, but the schema has it", k))
		}
	}
	for k := range settings {
		if s.settings[k] {
			continue
		}
		if !slices.Contains(unpublished, k) {
			e.Problems = append(e.Problems, fmt.Sprintf("%s: not a setting in the schema", k))
		}
		delete(settings, k)
	}
	known, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	res, err := s.schema.Validate(gojsonschema.NewBytesLoader(known))
	if err != nil {
		return fmt.Errorf("validating against the %s schema: %w", id, err)
	}
	for _, r := range res.Errors() {
		e.Problems = append(e.Problems, r.String())
	}
	if len(e.Problems) > 0 {
		slices.Sort(e.Problems)
		return e
	}
	return nil
}

type compiled struct {
	schema   *gojsonschema.Schema
	settings map[string]bool // top-level properties
	// skipped are the patterns that are not checked (dropPatterns).
	skipped []string
}

var cache sync.Map // id -> func() (*compiled, error)

func load(id string) (*compiled, error) {
	f, _ := cache.LoadOrStore(id, sync.OnceValues(func() (*compiled, error) { return compile(id) }))
	return f.(func() (*compiled, error))()
}

// modelsDev is a schema OpenCode's refers to by URL: the list of all known
// models, which a gateway's own model names are not on. A string stands in
// for it, which also keeps the loader off the network.
const (
	modelsDev        = "https://models.dev/model-schema.json"
	modelsDevStandIn = `{"$defs": {"Model": {"type": "string"}}}`
)

func compile(id string) (*compiled, error) {
	raw, err := files.ReadFile(id + "/schema.json")
	if err != nil {
		return nil, fmt.Errorf("no pinned schema %q", id)
	}
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("pinned schema %s: %w", id, err)
	}
	c := &compiled{settings: map[string]bool{}}
	props, _ := doc["properties"].(map[string]any)
	if len(props) == 0 {
		return nil, fmt.Errorf("pinned schema %s: no top-level properties", id)
	}
	for k := range props {
		c.settings[k] = true
	}
	c.skipped = dropPatterns(doc)
	// The library knows drafts up to 7. OpenCode's schema is 2020-12, but the
	// only newer keyword in it is prefixItems (one deprecated setting), which
	// is then not checked.
	delete(doc, "$schema")
	l := gojsonschema.NewSchemaLoader()
	l.Draft, l.AutoDetect = gojsonschema.Draft7, false
	if err := l.AddSchema(modelsDev, gojsonschema.NewStringLoader(modelsDevStandIn)); err != nil {
		return nil, err
	}
	c.schema, err = l.Compile(gojsonschema.NewGoLoader(doc))
	if err != nil {
		return nil, errors.Join(fmt.Errorf("pinned schema %s does not compile", id), err)
	}
	return c, nil
}

// dropPatterns removes the patterns Go's regexp does not support
// (lookarounds) from a schema and returns them.
func dropPatterns(node any) []string {
	var out []string
	switch n := node.(type) {
	case map[string]any:
		if p, ok := n["pattern"].(string); ok {
			if _, err := regexp.Compile(p); err != nil {
				delete(n, "pattern")
				out = append(out, p)
			}
		}
		for _, v := range n {
			out = append(out, dropPatterns(v)...)
		}
	case []any:
		for _, v := range n {
			out = append(out, dropPatterns(v)...)
		}
	}
	return out
}
