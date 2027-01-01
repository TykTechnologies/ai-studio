// Package vendorschema holds pinned copies of the JSON Schemas that the
// vendors of coding agents publish for their settings files, and validates
// documents against them. Nothing here uses the network, and a schema that
// refers to another one does not compile: `make agent-schemas-drift` compares
// the copies with upstream.
//
// Each directory keeps the vendor's LICENSE (and NOTICE) next to schema.json;
// sources.json says where a copy came from. The copies are never edited.
//
// Where a vendor publishes no schema, we write one from its documentation. Those
// are in own.json, and Own tells them apart.
package vendorschema

import (
	"bytes"
	"cmp"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/xeipuuv/gojsonschema"
)

// IDs of the pinned schemas.
const (
	ClaudeCode = "claude-code" // settings.json, managed-settings.json and served settings
	Codex      = "codex"       // config.toml; no schema is published for requirements.toml
	OpenCode   = "opencode"    // opencode.json
	Gemini     = "gemini"      // settings.json and system-defaults.json; no schema is published for policies

	// Our own.
	Copilot     = "copilot"      // managed-settings.json
	CopilotUser = "copilot-user" // settings.json, providers.json and mcp-config.json
)

// The licenses ask to be passed on with the schemas, also in a binary.
//
//go:embed sources.json own.json */schema.json */LICENSE */NOTICE
var files embed.FS

// ownSchema is an entry of own.json.
type ownSchema struct {
	ID, Vendor, License, Written string
	Docs                         []string
}

var own = sync.OnceValues(func() ([]ownSchema, error) {
	raw, err := files.ReadFile("own.json")
	if err != nil {
		return nil, err
	}
	var out []ownSchema
	return out, json.Unmarshal(raw, &out)
})

// Own returns the vendor for whose settings we wrote the schema id ourselves,
// or "" if the vendor publishes it.
func Own(id string) (vendor string, err error) {
	list, err := own()
	if i := slices.IndexFunc(list, func(s ownSchema) bool { return s.ID == id }); i >= 0 {
		vendor = list[i].Vendor
	}
	return vendor, err
}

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
// schemas late, so uncovered lists the settings of doc ("a", or "a.b" for one
// inside another) that are known to work
// although the schema lacks them or has an old form of them; they are left
// out, and the caller has to check them. One the schema accepts is refused,
// so that the list does not outlive its reason.
func Validate(id string, doc []byte, uncovered []string) error {
	s, err := load(id)
	if err != nil {
		return err
	}
	var settings map[string]any
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	if err := dec.Decode(&settings); err != nil {
		return fmt.Errorf("a settings document must be a JSON object: %w", err)
	}
	if settings == nil {
		return errors.New("a settings document must be a JSON object, not null")
	}
	// Only the last one would be checked.
	if key := repeatedKey(json.NewDecoder(bytes.NewReader(doc))); key != "" {
		return fmt.Errorf("the key %q is set twice in one object", key)
	}
	e := &ValidationError{Schema: id}
	for _, k := range uncovered {
		value, ok := Lookup(settings, k)
		if !ok {
			e.Problems = append(e.Problems, fmt.Sprintf("%s: listed as not covered by the schema, but not set", k))
			continue
		}
		path := strings.Split(k, ".")
		if s.settings[path[0]] {
			alone := value
			for _, key := range slices.Backward(path) {
				alone = map[string]any{key: alone}
			}
			problems, err := s.check(id, alone)
			if err != nil {
				return err
			}
			if len(problems) == 0 {
				e.Problems = append(e.Problems, fmt.Sprintf("%s: listed as not covered by the schema, but the schema accepts it", k))
			}
		}
		parent, _ := Lookup(settings, strings.Join(path[:len(path)-1], "."))
		delete(parent.(map[string]any), path[len(path)-1])
	}
	for k := range settings {
		if !s.settings[k] {
			e.Problems = append(e.Problems, fmt.Sprintf("%s: not a setting in the schema", k))
			delete(settings, k)
		}
	}
	problems, err := s.check(id, settings)
	if err != nil {
		return err
	}
	e.Problems = append(e.Problems, problems...)
	if len(e.Problems) > 0 {
		slices.Sort(e.Problems)
		return e
	}
	return nil
}

// Lookup returns the setting at path, such as "sandbox.enabled", in a decoded
// document, and the whole document for "".
func Lookup(settings map[string]any, path string) (any, bool) {
	var v any = settings
	if path == "" {
		return v, true
	}
	for _, key := range strings.Split(path, ".") {
		m, _ := v.(map[string]any)
		var ok bool
		if v, ok = m[key]; !ok {
			return nil, false
		}
	}
	return v, true
}

func (c *compiled) check(id string, settings any) ([]string, error) {
	doc, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	res, err := c.schema.Validate(gojsonschema.NewBytesLoader(doc))
	if err != nil {
		return nil, fmt.Errorf("validating against the %s schema: %w", id, err)
	}
	var out []string
	for _, r := range res.Errors() {
		out = append(out, r.String())
	}
	return out, nil
}

type compiled struct {
	schema   *gojsonschema.Schema
	settings map[string]bool // top-level properties
	skipped  []string
}

// Skipped describes the constraints of the schema id that Validate does not
// check, because the validator cannot.
func Skipped(id string) ([]string, error) {
	s, err := load(id)
	if err != nil {
		return nil, err
	}
	return slices.Clone(s.skipped), nil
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
	return compileSchema(id, raw)
}

func compileSchema(id string, raw []byte) (*compiled, error) {
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	err := dec.Decode(&doc)
	if err != nil {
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
	if c.skipped, err = prepare(doc, ""); err != nil {
		return nil, fmt.Errorf("pinned schema %s: %w", id, err)
	}
	slices.Sort(c.skipped)
	// The library knows drafts up to 7. OpenCode's schema is 2020-12; what
	// that has beyond them is in skipped.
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

// repeatedKey reads one value and returns a key that an object in it has
// twice, or "".
func repeatedKey(dec *json.Decoder) string {
	t, _ := dec.Token()
	open, ok := t.(json.Delim)
	if !ok {
		return ""
	}
	keys := map[string]bool{}
	for dec.More() {
		if open == '{' {
			t, _ := dec.Token()
			key, _ := t.(string)
			if keys[key] {
				return key
			}
			keys[key] = true
		}
		if key := repeatedKey(dec); key != "" {
			return key
		}
	}
	_, _ = dec.Token() // the end of the object or list
	return ""
}

// integerFormats are the ranges of the integer formats in the vendors'
// schemas. The library checks formats of strings only.
var integerFormats = map[string][2]string{
	"int8":   {"-128", "127"},
	"int16":  {"-32768", "32767"},
	"int32":  {"-2147483648", "2147483647"},
	"int64":  {"-9223372036854775808", "9223372036854775807"},
	"uint8":  {"0", "255"},
	"uint16": {"0", "65535"},
	"uint32": {"0", "4294967295"},
	"uint64": {"0", "18446744073709551615"},
	"uint":   {"0", "18446744073709551615"}, // on 64-bit machines
}

// addRange puts the range of an integer format on schema node n, where n has
// no narrower one.
func addRange(n map[string]any, limits [2]string) error {
	for i, keyword := range []string{"minimum", "maximum"} {
		limit, _ := new(big.Rat).SetString(limits[i])
		if has, ok := n[keyword]; ok {
			old, valid := new(big.Rat).SetString(fmt.Sprint(has))
			if !valid {
				return fmt.Errorf("%s %v is not a number", keyword, has)
			}
			if narrower := old.Cmp(limit); i == 0 && narrower >= 0 || i == 1 && narrower <= 0 {
				continue
			}
		}
		n[keyword] = json.Number(limits[i])
	}
	return nil
}

// newKeywords are the constraints of drafts after 7, which the library
// ignores.
var newKeywords = []string{
	"dependentRequired", "dependentSchemas", "maxContains", "minContains", "prefixItems",
	"unevaluatedItems", "unevaluatedProperties", "$dynamicRef", "$recursiveRef",
}

// prepare makes the schema node, which is at path, usable for the library. It
// removes the patterns that Go's regexp does not support (lookarounds), writes
// integer formats as ranges, and returns what is not checked. A reference to
// another schema is an error, because the library would fetch it.
func prepare(node any, path string) ([]string, error) {
	n, ok := node.(map[string]any)
	if !ok {
		return nil, nil // true or false
	}
	var out []string
	if ref, ok := n["$ref"].(string); ok && !strings.HasPrefix(ref, "#") {
		if url, _, _ := strings.Cut(ref, "#"); url != modelsDev {
			return nil, fmt.Errorf("%s refers to another schema, %s", at(path), ref)
		}
		out = append(out, at(path)+": the list of "+modelsDev)
	}
	if p, ok := n["pattern"].(string); ok {
		if _, err := regexp.Compile(p); err != nil {
			delete(n, "pattern")
			out = append(out, at(path)+": the pattern "+p)
		}
	}
	if f, ok := n["format"].(string); ok {
		if limits, ok := integerFormats[f]; ok {
			if err := addRange(n, limits); err != nil {
				return nil, fmt.Errorf("%s: %w", at(path), err)
			}
		} else if f != "double" && !gojsonschema.FormatCheckers.Has(f) { // any number is a double
			out = append(out, at(path)+": the format "+f)
		}
	}
	for _, k := range newKeywords {
		if _, ok := n[k]; ok {
			out = append(out, at(path)+": "+k)
		}
	}
	for k, v := range n {
		var under map[string]any // schemas by name
		switch k {
		case "default", "const", "enum", "examples":
			continue // values, not schemas
		case "properties", "patternProperties", "$defs", "definitions", "dependencies", "dependentSchemas":
			under, _ = v.(map[string]any)
		default:
			under = map[string]any{"": v}
			if list, ok := v.([]any); ok {
				under = map[string]any{}
				for i, sub := range list {
					under[strconv.Itoa(i)] = sub
				}
			}
		}
		for name, sub := range under {
			skipped, err := prepare(sub, strings.TrimSuffix(path+"/"+k+"/"+name, "/"))
			if err != nil {
				return nil, err
			}
			out = append(out, skipped...)
		}
	}
	return out, nil
}

// at names a place in a schema.
func at(path string) string { return cmp.Or(path, "the top level") }
