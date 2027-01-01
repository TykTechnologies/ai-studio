// Package emit compiles the canonical agent policy (package agentpolicy) into
// the settings files of each coding agent.
//
// An Emitter covers a range of versions of one agent type and declares, for
// every field of the policy, what those versions can do with it. Registry
// checks the emitter against that declaration: a field the agent cannot
// honor becomes a Warning, a field the emitter should have written and did
// not is an error, and so is output the vendor's schema refuses. Nothing in
// a policy is dropped without a trace.
//
// Some policies have no settings at all. Compile refuses a locked policy that
// loses an entry of a restriction, such as a deny rule (refused), and an
// emitter refuses one whose lock would hold nothing.
package emit

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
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
	// MachineOnly: with Served delivery, the field is in the machine's own
	// file, because the client does not take it from served settings.
	MachineOnly bool `json:"machine_only,omitempty"`
	// Note says more in a warning, such as what enforces the field instead.
	Note string `json:"note,omitempty"`
}

// Delivery is how the settings reach the developer's machine. It decides
// what can be locked.
type Delivery string

const (
	// Machine: a file, profile or registry value only an administrator can
	// change. It is complete on its own.
	Machine Delivery = "machine"
	// Served: Studio serves the settings to a signed-in client. The result
	// also has the machine file with what the client only takes from there.
	Served Delivery = "served"
	// User: the developer's own settings file. Nothing in it can be locked.
	User Delivery = "user"
)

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
	Versions Range    `json:"versions,omitzero"`
	Delivery Delivery `json:"delivery"`
	// Project is the project the settings are for, "" for none.
	Project string `json:"project,omitempty"`
	// Platform is the operating system of the machines, "windows", "macos" or
	// "linux" as in Warning.Platform, "" if it is not known. The settings are
	// then for macOS and Linux where they differ, and a warning says so.
	Platform string `json:"platform,omitempty"`
	// AgentSlug is the agent type in URLs and on tyk-ai's command line
	// (models.AgentTypeSlug), such as "claude-code".
	AgentSlug string `json:"agent_slug,omitempty"`
	// StudioURL is Studio's base URL, with its base path if it has one. The
	// token helper signs in there.
	StudioURL string `json:"studio_url,omitempty"`
	// SignInURL is the base URL of Studio's sign-in for this agent type, for
	// agents that sign in to the gateway themselves. SignInURL checks it.
	SignInURL string `json:"sign_in_url,omitempty"`
	// SignInAddrs are the addresses the host of SignInURL has for the
	// developers, if known.
	SignInAddrs []netip.Addr `json:"sign_in_addrs,omitempty"`
}

// Emitter writes the settings of one agent type for a range of versions.
type Emitter interface {
	// Name is unique and says which versions it is for: "opencode-2".
	Name() string
	AgentType() string
	Versions() Range
	// Capabilities has an entry for each of Fields, or is nil if the agent
	// has no such delivery.
	Capabilities(Delivery) map[Field]Capability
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
	// WarnNotEnforced: the agent can still do what the policy forbids, because
	// it has no such setting, no rules of the kind that an entry needs, or
	// rules that allow more than the entry says. Or it does not use a locked
	// setting at all, such as on one platform.
	WarnNotEnforced WarningCode = "not_enforced"
	// WarnExposes: whatever the policy says, the agent can be made to send
	// prompts or credentials to another address. Where the section is locked,
	// the admin confirms it like WarnNotEnforced.
	WarnExposes WarningCode = "exposes"
	// WarnRequires: it only works under a condition that the compiler cannot
	// check, which the message names.
	WarnRequires WarningCode = "requires"
	// WarnMayFail: in the case that the message names, the agent does not work
	// with these settings.
	WarnMayFail WarningCode = "may_fail"
	// WarnRecommended: the message names a setting the admin should add.
	WarnRecommended WarningCode = "recommended"
)

// Warning is a difference between the policy and what the agent will do.
type Warning struct {
	Code WarningCode `json:"code"`
	// Field is empty when the whole policy is concerned.
	Field Field `json:"field,omitempty"`
	// Versions are the ones concerned, zero for all that were asked for.
	Versions Range `json:"versions,omitzero"`
	// Platform is the only one concerned, such as "windows", empty for all.
	Platform string `json:"platform,omitempty"`
	Message  string `json:"message"`
}

// Document is a settings file before it is written out.
type Document struct {
	// Name is the file's name, such as "managed-settings.json".
	Name     string
	Settings any
	// Format is how Settings is written, JSON by default.
	Format Format
	// Schema is the vendor schema (package vendorschema) Settings must
	// follow. Where the vendor publishes none, NoSchema says so instead.
	Schema   string
	NoSchema string
	// Uncovered are the settings in Settings that the agent has and
	// the pinned schema lacks (vendorschema.Validate).
	Uncovered []Uncovered
	// Lists says how the agent reads each list in Settings, for Diff. A key is
	// a path with dots in between, and "*" stands for any one key. Lists
	// inside a list are part of its entries.
	Lists map[string]ListMerge
}

// Uncovered is a setting the vendor's schema does not cover ("a", or "a.b"
// for one inside another), with our own
// check of its value as decoded JSON.
type Uncovered struct {
	Setting string
	Check   func(value any) error
}

// File is a finished settings file.
type File struct {
	Name    string `json:"name"`
	Content string `json:"content"`
	// Unchecked says why Content was not checked against a vendor schema, or
	// which parts of the schema were not. It is "" after a full check.
	Unchecked string `json:"unchecked,omitempty"`
	// Uncovered are the settings in Content that the vendor's schema does
	// not cover. They passed our own check only.
	Uncovered []string `json:"uncovered,omitempty"`

	// For Diff.
	settings map[string]any
	lists    map[string]ListMerge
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
	// unenforced are those of warnings that came from Unenforced.
	unenforced []Warning
	blocked    map[Field]bool
}

// Blocked says that nothing f forbids gets through, although the agent has
// no such setting: another one blocks it. For any other field it is an error.
func (o *Output) Blocked(f Field) {
	if o.blocked == nil {
		o.blocked = map[Field]bool{}
	}
	o.blocked[f] = true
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
func (o *Output) Partial(f Field, message string) { o.Warn(WarnPartial, f, message) }

// Unenforced is Partial for an entry that the agent has no way to express,
// although it has rules of that kind, so that something the policy forbids
// gets through. An entry that is written but matches more, or that is lost
// where nothing gets through, is only Partial. Where the agent has no rules
// of that kind, the warning is WarnNotEnforced.
//
// An emitter can call it for every list of rules alike: refused decides by
// the field, and an allow rule that is lost stays a warning.
func (o *Output) Unenforced(f Field, message string) {
	o.Partial(f, message)
	o.unenforced = append(o.unenforced, Warning{Field: f, Message: message})
}

// Warn adds a warning that depends on more than the capability matrix.
func (o *Output) Warn(code WarningCode, f Field, message string) {
	o.warnings = append(o.warnings, Warning{Code: code, Field: f, Message: message})
}

// WarnWindows is Warn for what only concerns native Windows.
func (o *Output) WarnWindows(code WarningCode, f Field, message string) {
	o.warnings = append(o.warnings, Warning{Code: code, Field: f, Platform: "windows", Message: message})
}

// AgentTypes are the agent types that r has an emitter for, sorted.
func (r *Registry) AgentTypes() []string { return slices.Sorted(maps.Keys(r.byType)) }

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

// CompileError is why an emitter has no settings for a policy.
type CompileError struct {
	Emitter string
	Err     error
}

func (e *CompileError) Error() string { return fmt.Sprintf("emitter %s: %v", e.Emitter, e.Err) }

func (e *CompileError) Unwrap() error { return e.Err }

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
	found := false
	for _, d := range []Delivery{Machine, Served, User} {
		caps := e.Capabilities(d)
		if caps == nil {
			continue
		}
		found = true
		if err := checkCapabilities(e, caps); err != nil {
			return fmt.Errorf("%s: %w", d, err)
		}
	}
	if !found {
		return errors.New("no capability matrix")
	}
	return nil
}

func checkCapabilities(e Emitter, caps map[Field]Capability) error {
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
	Delivery Delivery             `json:"delivery"`
	Fields   map[Field]Capability `json:"fields"`
}

// Matrices returns the capabilities of an agent type, newest versions first.
// Versions in none of them are not supported.
func (r *Registry) Matrices(agentType string) []Matrix {
	var out []Matrix
	for _, e := range r.byType[agentType] {
		for _, d := range []Delivery{Machine, Served, User} {
			if caps := e.Capabilities(d); caps != nil {
				out = append(out, Matrix{Emitter: e.Name(), Versions: e.Versions(), Delivery: d, Fields: maps.Clone(caps)})
			}
		}
	}
	return out
}

// Support is what one version of an agent does with a field:
// UnsupportedVersion when no emitter covers it. For a section, it is what the
// version does with a locked section that sets no field.
func (r *Registry) Support(agentType, version string, d Delivery, f Field) (Support, error) {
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
		caps := e.Capabilities(d)
		if caps == nil {
			return "", fmt.Errorf("no delivery %q", d)
		}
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
		return nil, &CompileError{Emitter: emitters[i].Name(), Err: err}
	}
	return res, nil
}

// cleartextWarnings warns about http:// addresses to which the agent sends
// credentials or prompts. They stay possible for internal networks. written
// reports whether the agent gets a field.
func cleartextWarnings(p *agentpolicy.Policy, written func(Field) bool) []Warning {
	var out []Warning
	check := func(f Field, what, raw string) {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "http" || !written(f) {
			return
		}
		if addr, err := netip.ParseAddr(u.Hostname()); u.Hostname() == "localhost" || err == nil && addr.IsLoopback() {
			return
		}
		out = append(out, Warning{Code: WarnRequires, Field: f,
			Message: fmt.Sprintf("An agent that uses %s sends %s without encryption. Use https, unless the network in between is trusted.", raw, what)})
	}
	if g := p.Gateway; g != nil {
		for _, format := range slices.Sorted(maps.Keys(g.BaseURLs)) {
			check(Field("gateway.base_urls."+format), "the gateway token and the prompts", g.BaseURLs[format])
		}
	}
	if p.MCP != nil {
		for _, s := range p.MCP.Required {
			check("mcp.required", "tool calls", s.URL)
		}
	}
	if p.Telemetry != nil {
		check("telemetry.endpoint", "telemetry", p.Telemetry.Endpoint)
	}
	return out
}

func compile(e Emitter, in Input) (*Result, error) {
	caps := e.Capabilities(in.Delivery)
	if caps == nil {
		return nil, fmt.Errorf("no delivery %q", in.Delivery)
	}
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
	if err := refused(e.AgentType(), out.unenforced, in.Delivery, enforcement, func(f Field) bool {
		return written(effective(caps[f], versions))
	}); err != nil {
		return nil, err
	}
	partial := map[Field]bool{}
	warned := map[Field]bool{}
	for _, w := range out.warnings {
		warned[w.Field] = true
		partial[w.Field] = partial[w.Field] || w.Code == WarnPartial || w.Code == WarnNotEnforced
	}

	warnings := append(outside, out.warnings...)
	for _, f := range set {
		c, ok := caps[f]
		if !ok {
			c = sectionCapability(caps, f)
		}
		support := effective(c, versions)
		consequence := unenforcedText(f, policy)
		if out.blocked[f] && consequence != "" && !written(support) {
			consequence = ""
			delete(out.blocked, f)
		}
		warnings = append(warnings, fieldWarnings(f, c, support, enforcement[f], versions, consequence)...)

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
			if f == defaultModel { // left out, so there is nothing to change
				warnings = slices.DeleteFunc(warnings, func(w Warning) bool { return w.Field == f && w.Code == WarnNotLockable })
			}
		case mark != expected(support, enforcement[f]):
			return nil, fmt.Errorf("%s must be written with enforcement %s, not %s", f, expected(support, enforcement[f]), mark)
		case marked && len(out.docs) == 0:
			return nil, fmt.Errorf("%s was marked as written, but there is no settings file", f)
		}
		delete(out.marks, f)
		delete(warned, f)
	}
	for f := range out.marks {
		return nil, fmt.Errorf("%s was written, but the policy does not set it", f)
	}
	for f := range out.blocked {
		return nil, fmt.Errorf("%s was marked as blocked, which has no effect there", f)
	}
	delete(warned, "") // about the result as a whole
	for f := range warned {
		return nil, fmt.Errorf("a warning about %s, which the policy does not set", f)
	}

	warnings = append(warnings, cleartextWarnings(in.Policy, func(f Field) bool {
		c, ok := caps[f]
		return ok && written(effective(c, versions))
	})...)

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

// refused is the one place that decides whether an entry the agent does not
// enforce makes the policy unusable for it: if its field is mustEnforce, and
// locked. Where the agent has no such setting at all, or no rules of that
// kind, the policy can be used, and a warning says what is not enforced.
func refused(agentType string, unenforced []Warning, d Delivery, enforcement map[Field]agentpolicy.Enforcement, has func(Field) bool) error {
	refuses := map[Field]bool{}
	for f, r := range restrictions {
		refuses[f] = r == mustEnforce && d != User && enforcement[f] == agentpolicy.Lock && has(f)
	}
	var entries []string
	var fields []Field
	for _, w := range unenforced {
		if refuses[w.Field] {
			if !slices.Contains(fields, w.Field) {
				fields = append(fields, w.Field)
			}
			entries = append(entries, fmt.Sprintf("%s: %s", w.Field, strings.TrimSuffix(w.Message, ".")))
		}
	}
	if len(entries) == 0 {
		return nil
	}
	return &UnenforcedError{fields, fmt.Sprintf("the policy locks entries that %s cannot enforce. %s. Rewrite these entries, do not lock their section, or assign a separate pack to this agent type", agentType, strings.Join(entries, ". "))}
}

// UnenforcedError: the policy locks entries that the agent does not enforce.
// Its text quotes them, so it is not for a log: that gets the Fields.
type UnenforcedError struct {
	Fields []Field
	text   string
}

func (e *UnenforcedError) Error() string { return e.text }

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
// one that can be locked in the most versions. MCPMode is none of them: it is
// about lists that such a section does not have.
func sectionCapability(caps map[Field]Capability, section Field) Capability {
	var best *Capability
	for _, f := range fields {
		c := caps[f]
		if f.Section() != string(section) || f == MCPMode || c.Support != Lockable && c.Support != LockOnly {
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

// Restricts says whether f forbids something in p, so that a warning about it
// can mean that the agent or its user may do more than the policy says.
func Restricts(f Field, p *agentpolicy.Policy) bool { return unenforcedText(f, p) != "" }

// unenforcedText says what the agent can do if it has no setting for f, or ""
// if f restricts nothing in p.
func unenforcedText(f Field, p *agentpolicy.Policy) string {
	switch {
	case restrictions[f] == unrestricted, f == "sandbox.mode" && p.Sandbox.Mode == agentpolicy.SandboxOff:
		return ""
	case f == "permissions.ask":
		return "so it can do what the policy lists here without asking"
	}
	return "so it can still do what the policy forbids here"
}

// fieldWarnings warns about what the agent does not do with f. consequence is
// unenforcedText, or "" if something else blocks it.
func fieldWarnings(f Field, c Capability, support Support, want agentpolicy.Enforcement, versions Range, consequence string) []Warning {
	var out []Warning
	warn := func(code WarningCode, r Range, msg string) {
		if c.Note != "" {
			msg += " " + c.Note
		}
		out = append(out, Warning{Code: code, Field: f, Versions: r, Message: msg})
	}
	absent := func(s Support, r Range) {
		code, msg := WarnUnsupported, "The agent has no such setting"
		if s == Ignored {
			code, msg = WarnIgnored, "The client ignores this setting silently"
		}
		if consequence != "" {
			code, msg = WarnNotEnforced, msg+", "+consequence
		}
		warn(code, r, msg+".")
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

// file checks the document against its schema and encodes it.
func (d Document) file() (File, error) {
	if d.Name == "" || (d.Schema == "") == (d.NoSchema == "") {
		return File{}, errors.New("a document needs a name, and either a schema or the reason there is none")
	}
	if !fileName.MatchString(d.Name) {
		return File{}, errors.New("not a file name of letters, digits, dots, dashes and underscores")
	}
	raw, err := encodeJSON(d.Settings, "")
	if err != nil {
		return File{}, err
	}
	out := File{Name: d.Name, Unchecked: d.NoSchema}
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		return File{}, fmt.Errorf("a settings document must be a JSON object: %w", err)
	}
	for _, u := range d.Uncovered {
		value, _ := vendorschema.Lookup(settings, u.Setting)
		if err := u.Check(value); err != nil {
			return File{}, fmt.Errorf("%s: %w", u.Setting, err)
		}
		out.Uncovered = append(out.Uncovered, u.Setting)
	}
	if d.Schema != "" {
		if err := vendorschema.Validate(d.Schema, raw, out.Uncovered); err != nil {
			return File{}, err
		}
	}
	if d.Schema != "" {
		skipped, err := vendorschema.Skipped(d.Schema)
		if err != nil {
			return File{}, err
		}
		if len(skipped) > 0 {
			out.Unchecked = "The vendor's schema was applied without: " + strings.Join(skipped, "; ")
		}
		if vendor, err := vendorschema.Own(d.Schema); err != nil {
			return File{}, err
		} else if vendor != "" {
			out.Unchecked = vendor + " publishes no schema for this file. It was checked against our own, which we wrote from " + vendor + "'s documentation."
		}
	}
	content, err := d.Format.Encode(settings)
	if err != nil {
		return File{}, err
	}
	out.Content, out.settings, out.lists = string(content), settings, d.Lists
	return out, nil
}
