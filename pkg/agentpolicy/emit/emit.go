// Package emit compiles the canonical agent policy (package agentpolicy) into
// the settings files of each coding agent.
//
// An Emitter covers a range of versions of one agent type and declares, for
// every field of the policy, what those versions can do with it. Registry
// checks the emitter against that declaration: a field the agent cannot
// honor becomes a Warning, a field the emitter should have written and did
// not is an error, and so is output the vendor's schema refuses. Nothing in
// a policy is dropped without a trace.
package emit

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/vendorschema"
)

// Support is what an agent does with a field of the policy.
type Support string

const (
	// Lockable: it can be set as a default or locked.
	Lockable Support = "lockable"
	// DefaultOnly: it can be set, but the user can always change it.
	DefaultOnly Support = "default_only"
	// LockOnly: it can be set, and then the user can never change it.
	LockOnly Support = "lock_only"
	// Unsupported: the agent has no such setting.
	Unsupported Support = "unsupported"
	// Ignored: the client skips the setting without telling anyone, so it
	// looks governed and is not.
	Ignored Support = "ignored"
	// UnsupportedVersion: no emitter covers this version of the agent. Never
	// declared by an emitter.
	UnsupportedVersion Support = "unsupported_version"
)

// Capability is one field in an emitter's matrix.
type Capability struct {
	Support Support `json:"support"`
	// Since is the first version Support applies to, "" for the emitter's
	// whole range; Before is what earlier versions do with the field:
	// Unsupported or Ignored.
	Since  string  `json:"since,omitempty"`
	Before Support `json:"before,omitempty"`
	// Note says more in a warning, such as what enforces the field instead.
	Note string `json:"note,omitempty"`
}

// Input is what is compiled.
type Input struct {
	// Policy is checked like a document that is published. As an emitter gets
	// it, it has nil for every list that sets nothing.
	// A list that is empty blocks everything.
	Policy *agentpolicy.Policy `json:"-"`
	// AgentType is the id in the agent type catalog, such as "claude_code".
	AgentType string `json:"agent_type"`
	// Versions are the versions that will read the result. One file often
	// serves clients nobody has counted, and the zero Range says so: the
	// warnings then cover all of them.
	Versions Range `json:"versions,omitzero"`
	// Project is the project the settings are for, "" for none.
	Project string `json:"project,omitempty"`
}

// Emitter writes the settings of one agent type for a range of versions.
type Emitter interface {
	// Name is unique and says which versions it is for: "opencode-2".
	Name() string
	AgentType() string
	Versions() Range
	// Capabilities has an entry for each of Fields.
	Capabilities() map[Field]Capability
	// Emit adds the documents for in.Policy to out, and marks each field it
	// wrote with out.Set or out.Lock.
	Emit(in Input, out *Output) error
}

// WarningCode classifies a Warning.
type WarningCode string

const (
	WarnUnsupported        WarningCode = "unsupported"
	WarnIgnored            WarningCode = "ignored"
	WarnUnsupportedVersion WarningCode = "unsupported_version"
	// WarnNotLockable: the policy locks a field the user can still change.
	WarnNotLockable WarningCode = "not_lockable"
	// WarnAlwaysLocked: the policy lets the user change a field they cannot.
	WarnAlwaysLocked WarningCode = "always_locked"
	// WarnPartial: part of a field's value has no equivalent.
	WarnPartial WarningCode = "partial"
	// WarnNotWritten: the agent has the setting, but nothing of the field's
	// value has an equivalent.
	WarnNotWritten WarningCode = "not_written"
)

// Warning is a difference between the policy and what the agent will do.
type Warning struct {
	Code WarningCode `json:"code"`
	// Field is empty when the whole policy is concerned.
	Field Field `json:"field,omitempty"`
	// Versions are the ones concerned, zero for all that were asked for.
	Versions Range  `json:"versions,omitzero"`
	Message  string `json:"message"`
}

// Document is a settings file before it is written out.
type Document struct {
	// Name is the file's name, such as "managed-settings.json".
	Name string
	// Settings is encoded as JSON.
	Settings any
	// Schema is the vendor schema (package vendorschema) Settings must
	// follow. Where the vendor publishes none, NoSchema says so instead.
	Schema   string
	NoSchema string
	// Unpublished are top-level settings the agent has and the pinned schema
	// lacks (vendorschema.Validate).
	Unpublished []string
}

// File is a finished settings file.
type File struct {
	Name    string `json:"name"`
	Content string `json:"content"`
	// Unchecked says why Content was not checked against a vendor schema, or
	// which parts of the schema were not. It is "" after a full check.
	Unchecked string `json:"unchecked,omitempty"`
	// Uncovered are the settings in Content that the vendor's schema does
	// not have, so they were not checked.
	Uncovered []string `json:"uncovered,omitempty"`
}

// Result is a compiled policy.
type Result struct {
	Emitter  string    `json:"emitter"`
	Files    []File    `json:"files"`
	Warnings []Warning `json:"warnings"`
}

// Output collects what an Emitter writes.
type Output struct {
	docs     []Document
	marks    map[Field]agentpolicy.Enforcement
	warnings []Warning
}

// Add adds a settings file.
func (o *Output) Add(d Document) { o.docs = append(o.docs, d) }

// Set marks fields as written in a way the user can change.
func (o *Output) Set(fields ...Field) { o.mark(agentpolicy.Default, fields) }

// Lock marks fields as written in a way the user cannot change.
func (o *Output) Lock(fields ...Field) { o.mark(agentpolicy.Lock, fields) }

func (o *Output) mark(e agentpolicy.Enforcement, fields []Field) {
	if o.marks == nil {
		o.marks = map[Field]agentpolicy.Enforcement{}
	}
	for _, f := range fields {
		o.marks[f] = e
	}
}

// Partial warns that part of f's value, which message names, has no
// equivalent in the agent. If nothing of it has, f is not marked either, and
// the warning becomes WarnNotWritten.
func (o *Output) Partial(f Field, message string) {
	o.warnings = append(o.warnings, Warning{Code: WarnPartial, Field: f, Message: message})
}

// ErrNoEmitter is returned for an agent type without an emitter.
var ErrNoEmitter = errors.New("no settings can be compiled for this agent type")

// UnsupportedVersionError is returned when no emitter covers any of the
// versions asked for.
type UnsupportedVersionError struct {
	AgentType string
	Versions  Range
	Supported []Range
}

func (e *UnsupportedVersionError) Error() string {
	return fmt.Sprintf("%s: unsupported version (%s); supported: %v", e.AgentType, e.Versions, e.Supported)
}

// Registry holds the emitters.
type Registry struct {
	// byType is sorted by version, newest first.
	byType map[string][]Emitter
}

// NewRegistry checks the emitters: every field declared, no two for the same
// version.
func NewRegistry(emitters ...Emitter) (*Registry, error) {
	r := &Registry{byType: map[string][]Emitter{}}
	names := map[string]bool{}
	for _, e := range emitters {
		if e.Name() == "" || names[e.Name()] {
			return nil, fmt.Errorf("emitter name %q is empty or used twice", e.Name())
		}
		names[e.Name()] = true
		if e.AgentType() == "" {
			return nil, fmt.Errorf("emitter %s has no agent type", e.Name())
		}
		if err := checkEmitter(e); err != nil {
			return nil, fmt.Errorf("emitter %s: %w", e.Name(), err)
		}
		for _, other := range r.byType[e.AgentType()] {
			if e.Versions().overlaps(other.Versions()) {
				return nil, fmt.Errorf("emitters %s and %s cover the same versions", other.Name(), e.Name())
			}
		}
		r.byType[e.AgentType()] = append(r.byType[e.AgentType()], e)
	}
	for _, es := range r.byType {
		slices.SortFunc(es, func(a, b Emitter) int {
			return compareMin(b.Versions(), a.Versions())
		})
	}
	return r, nil
}

func checkEmitter(e Emitter) error {
	if err := e.Versions().check(); err != nil {
		return err
	}
	caps := e.Capabilities()
	for _, f := range fields {
		c, ok := caps[f]
		if !ok {
			return fmt.Errorf("%s: not in the capability matrix", f)
		}
		switch c.Support {
		case Lockable, DefaultOnly, LockOnly, Unsupported, Ignored:
		default:
			return fmt.Errorf("%s: support %q", f, c.Support)
		}
		if (c.Since == "") != (c.Before == "") {
			return fmt.Errorf("%s: since and before go together", f)
		}
		if c.Since == "" {
			continue
		}
		if err := (Range{Min: c.Since}).check(); err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		if c.Before != Unsupported && c.Before != Ignored {
			return fmt.Errorf("%s: before %q", f, c.Before)
		}
		if !written(c.Support) {
			return fmt.Errorf("%s: a field that is %s needs no since", f, c.Support)
		}
		if !e.Versions().startsBefore(c.Since) || !e.Versions().goesPast(c.Since) {
			return fmt.Errorf("%s: since %s is not inside the emitter's versions", f, c.Since)
		}
	}
	if len(caps) != len(fields) {
		return fmt.Errorf("the capability matrix has %d fields, the policy %d", len(caps), len(fields))
	}
	return nil
}

// written reports whether a field with this support reaches the agent.
func written(s Support) bool { return s == Lockable || s == DefaultOnly || s == LockOnly }

// Matrix is what the versions one emitter covers do with each field.
type Matrix struct {
	Emitter  string               `json:"emitter"`
	Versions Range                `json:"versions"`
	Fields   map[Field]Capability `json:"fields"`
}

// Matrices returns the capabilities of an agent type, newest versions first.
// Versions in none of them are not supported.
func (r *Registry) Matrices(agentType string) []Matrix {
	var out []Matrix
	for _, e := range r.byType[agentType] {
		out = append(out, Matrix{Emitter: e.Name(), Versions: e.Versions(), Fields: maps.Clone(e.Capabilities())})
	}
	return out
}

// Support is what one version of an agent does with a field:
// UnsupportedVersion when no emitter covers it. For a section, it is what the
// version does with a locked section that sets no field.
func (r *Registry) Support(agentType, version string, f Field) (Support, error) {
	isSection := slices.ContainsFunc(fields, func(other Field) bool { return other.Section() == string(f) })
	if !isSection && !slices.Contains(fields, f) {
		return "", fmt.Errorf("the policy has no field %q", f)
	}
	v, err := Exactly(version)
	if err != nil {
		return "", err
	}
	if _, ok := r.byType[agentType]; !ok {
		return "", ErrNoEmitter
	}
	for _, e := range r.byType[agentType] {
		if !covers(e.Versions(), version) {
			continue
		}
		caps := e.Capabilities()
		if isSection {
			return effective(sectionCapability(caps, f), v), nil
		}
		return effective(caps[f], v), nil
	}
	return UnsupportedVersion, nil
}

func covers(r Range, version string) bool {
	return !(r.Min != "" && less(version, r.Min)) && !(r.Max != "" && !less(version, r.Max))
}

// effective is the best any of the versions does with the field.
func effective(c Capability, versions Range) Support {
	if c.Since != "" && versions.endsBefore(c.Since) {
		return c.Before
	}
	return c.Support
}

// Compile compiles a policy. When in.Versions spans several emitters, the
// newest one is used and a warning names the versions it leaves out.
func (r *Registry) Compile(in Input) (*Result, error) {
	if in.Policy == nil {
		return nil, errors.New("no policy to compile")
	}
	if err := in.Versions.check(); err != nil {
		return nil, err
	}
	emitters := r.byType[in.AgentType]
	if len(emitters) == 0 {
		return nil, fmt.Errorf("%q: %w", in.AgentType, ErrNoEmitter)
	}
	i := slices.IndexFunc(emitters, func(e Emitter) bool { return e.Versions().overlaps(in.Versions) })
	if i < 0 {
		err := &UnsupportedVersionError{AgentType: in.AgentType, Versions: in.Versions}
		for _, e := range emitters {
			err.Supported = append(err.Supported, e.Versions())
		}
		return nil, err
	}
	res, err := compile(emitters[i], in)
	if err != nil {
		return nil, fmt.Errorf("emitter %s: %w", emitters[i].Name(), err)
	}
	return res, nil
}

func compile(e Emitter, in Input) (*Result, error) {
	policy, doc, err := normalize(in.Policy)
	if err != nil {
		return nil, err
	}
	// The emitter sees the versions that its output is for.
	versions := e.Versions().intersect(in.Versions)
	outside := versionWarnings(e.Versions(), in.Versions)
	in.Policy, in.Versions = policy, versions
	set, enforcement, err := setFields(policy, doc)
	if err != nil {
		return nil, err
	}
	out := &Output{}
	if err := e.Emit(in, out); err != nil {
		return nil, err
	}
	partial := map[Field]bool{}
	for _, w := range out.warnings {
		partial[w.Field] = true
	}

	caps := e.Capabilities()
	warnings := append(outside, out.warnings...)
	for _, f := range set {
		c, ok := caps[f]
		if !ok {
			c = sectionCapability(caps, f)
		}
		support := effective(c, versions)
		warnings = append(warnings, fieldWarnings(f, c, support, enforcement[f], versions)...)

		mark, marked := out.marks[f]
		switch {
		case !written(c.Support):
			if marked {
				return nil, fmt.Errorf("%s was written, but the matrix says %s", f, c.Support)
			}
		case !written(support):
			// None of these versions reads it, so it does not matter.
		case !marked:
			if !partial[f] {
				return nil, fmt.Errorf("%s is set in the policy and was neither written nor warned about", f)
			}
			for i, w := range warnings {
				if w.Field == f && w.Code == WarnPartial {
					warnings[i].Code = WarnNotWritten
				}
			}
		case mark != expected(support, enforcement[f]):
			return nil, fmt.Errorf("%s must be written with enforcement %s, not %s", f, expected(support, enforcement[f]), mark)
		case marked && len(out.docs) == 0:
			return nil, fmt.Errorf("%s was marked as written, but there is no settings file", f)
		}
		delete(out.marks, f)
		delete(partial, f)
	}
	for f := range out.marks {
		return nil, fmt.Errorf("%s was written, but the policy does not set it", f)
	}
	for f := range partial {
		return nil, fmt.Errorf("a warning about %s, which the policy does not set", f)
	}

	res := &Result{Emitter: e.Name(), Files: []File{}, Warnings: []Warning{}}
	names := map[string]bool{}
	for _, d := range out.docs {
		if names[d.Name] {
			return nil, fmt.Errorf("two files named %s", d.Name)
		}
		names[d.Name] = true
		f, err := d.file()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d.Name, err)
		}
		res.Files = append(res.Files, f)
	}
	res.Warnings = append(res.Warnings, warnings...)
	slices.SortStableFunc(res.Warnings, func(a, b Warning) int { return cmp.Compare(a.Field, b.Field) })
	return res, nil
}

// expected is how a field must be written: as the policy says, unless the
// agent only knows one way.
func expected(s Support, want agentpolicy.Enforcement) agentpolicy.Enforcement {
	switch s {
	case DefaultOnly:
		return agentpolicy.Default
	case LockOnly:
		return agentpolicy.Lock
	}
	return want
}

// sectionCapability is what can be done with a locked section that sets no
// field: lock it, if any of its fields can be locked. Of several, it is the
// one that can be locked in the most versions.
func sectionCapability(caps map[Field]Capability, section Field) Capability {
	var best *Capability
	for _, f := range fields {
		c := caps[f]
		if f.Section() != string(section) || c.Support != Lockable && c.Support != LockOnly {
			continue
		}
		if best == nil || best.Since != "" && (c.Since == "" || less(c.Since, best.Since)) {
			best = &c
		}
	}
	if best == nil {
		return Capability{Support: Unsupported, Note: "The section is locked and sets nothing, and the agent cannot lock it."}
	}
	return Capability{Support: best.Support, Since: best.Since, Before: best.Before}
}

func versionWarnings(covered, asked Range) []Warning {
	var out []Warning
	warn := func(outside Range) {
		out = append(out, Warning{Code: WarnUnsupportedVersion, Versions: outside, Message: fmt.Sprintf(
			"These settings are for versions %s. They do not govern clients of versions %s.", covered, outside)})
	}
	if asked.startsBefore(covered.Min) {
		warn(Range{Min: asked.Min, Max: covered.Min})
	}
	if covered.Max != "" && (asked.Max == "" || less(covered.Max, asked.Max)) {
		warn(Range{Min: covered.Max, Max: asked.Max})
	}
	return out
}

func fieldWarnings(f Field, c Capability, support Support, want agentpolicy.Enforcement, versions Range) []Warning {
	var out []Warning
	warn := func(code WarningCode, r Range, msg string) {
		if c.Note != "" {
			msg += " " + c.Note
		}
		out = append(out, Warning{Code: code, Field: f, Versions: r, Message: msg})
	}
	absent := func(s Support, r Range) {
		if s == Ignored {
			warn(WarnIgnored, r, "The client ignores this setting silently: the user is not governed by it.")
		} else {
			warn(WarnUnsupported, r, "The agent has no such setting.")
		}
	}
	if !written(support) {
		absent(support, Range{})
		return out
	}
	applies := Range{}
	if versions.startsBefore(c.Since) {
		absent(c.Before, Range{Min: versions.Min, Max: c.Since})
		applies = Range{Min: c.Since, Max: versions.Max}
	}
	switch {
	case support == DefaultOnly && want == agentpolicy.Lock:
		warn(WarnNotLockable, applies, "The policy locks this, but the user can change it.")
	case support == LockOnly && want == agentpolicy.Default:
		warn(WarnAlwaysLocked, applies, "The policy lets the user change this, but the agent only takes it as locked.")
	}
	return out
}

// fileName is a path below the directory the files are put in. No part of it
// is empty, only dots, or ends in a dot, which Windows drops.
var fileName = regexp.MustCompile(`^` + namePart + `(/` + namePart + `)*$`)

const namePart = `\.?[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*`

// file encodes the document and checks it against its schema.
func (d Document) file() (File, error) {
	if d.Name == "" || (d.Schema == "") == (d.NoSchema == "") {
		return File{}, errors.New("a document needs a name, and either a schema or the reason there is none")
	}
	if !fileName.MatchString(d.Name) {
		return File{}, errors.New("not a file name of letters, digits, dots, dashes and underscores")
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(d.Settings); err != nil {
		return File{}, err
	}
	if d.Schema != "" {
		if err := vendorschema.Validate(d.Schema, buf.Bytes(), d.Unpublished); err != nil {
			return File{}, err
		}
	}
	unchecked := d.NoSchema
	var uncovered []string
	if d.Schema != "" {
		skipped, err := vendorschema.Skipped(d.Schema)
		if err != nil {
			return File{}, err
		}
		if len(skipped) > 0 {
			unchecked = "The vendor's schema was applied without: " + strings.Join(skipped, "; ")
		}
		var settings map[string]json.RawMessage
		if len(d.Unpublished) > 0 {
			if err := json.Unmarshal(buf.Bytes(), &settings); err != nil {
				return File{}, err
			}
		}
		for _, name := range d.Unpublished {
			if _, ok := settings[name]; ok {
				uncovered = append(uncovered, name)
			}
		}
	}
	return File{Name: d.Name, Content: buf.String(), Unchecked: unchecked, Uncovered: uncovered}, nil
}
