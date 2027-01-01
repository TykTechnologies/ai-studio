// Package hook decides about the tool calls of a coding agent with the tool
// rules of its policy, on the developer's machine. The decision needs no
// network and no keychain: Studio signs the rules, and tyk-ai fetches them and
// uploads the decisions in the background.
//
// Agents let a call run when a hook ends with exit code 0 and says nothing, so
// each failure here has to be an answer or another exit code.
package hook

import (
	"cmp"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// Budget is how long a decision may take, from the start of the program. It is
// far less than the 10 seconds that clients give a hook, after which they would
// let the call run, or block it, without a record. A decision normally takes a
// few milliseconds: the rest is for a machine that is busy with other programs.
const Budget = time.Second

// maxPayload is the most that is read of an event.
const maxPayload = 64 << 20

// MCPRule is the rule id of a decision by the policy's lists of MCP servers.
// The ids of rules start with a letter or digit.
const MCPRule = "_mcp"

// Options are what Check works with.
type Options struct {
	Agent    string
	In       io.Reader
	SeedPath string
	// Cache is the one for a Studio, with the sign-in there.
	Cache func(studio string) Cache
	Now   func() time.Time
	// Deadline is when Check returns at the latest.
	Deadline time.Time

	machine machine
	// powerShell reports whether a call can run in PowerShell, elsewhere than
	// on Windows.
	powerShell func() bool
	evaluate   func(*toolrule.Set, toolrule.Call) toolrule.Decision
}

// Result is what Check found.
type Result struct {
	// Seed is nil if there is none.
	Seed  *Seed
	Event Event
	// FailClosed: the client's command for the hook says that the hook denies a
	// call that it cannot read or check at all. The rules can be of another day
	// than the command. Check does not set it.
	FailClosed bool
	// Unread: the event was not understood, so neither is how its client reads
	// an answer.
	Unread bool
	// Outcome is "" for no opinion: the agent's own permissions decide.
	Outcome toolrule.Outcome
	Reason  string
	// Err is why there is no decision. The hook then has to fail.
	Err error
	// Decision is the record for Studio, nil if no rule can be about the event.
	Decision *Decision
}

// progress is what a check knows so far.
type progress struct {
	mu     sync.Mutex
	result Result
	// rules are the seed's until loaded.
	rules        *rules
	read, loaded bool // the event, the rules in force
}

func (p *progress) set(change func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change()
}

// Check decides about the event in o.In. It returns by the deadline, also if
// the decision is not made by then.
func Check(o Options) Result {
	if o.evaluate == nil {
		o.evaluate = (*toolrule.Set).Evaluate
	}
	if o.machine.resolve == nil {
		o.machine = thisMachine()
	}
	if o.powerShell == nil {
		o.powerShell = func() bool { return thisShells().powerShell() }
	}
	p := &progress{}
	done := make(chan Result, 1)
	go func() {
		defer func() {
			if recover() != nil {
				done <- p.failed(GapError, errors.New("the tool rules could not be checked: internal error"), o.Now())
			}
		}()
		done <- p.check(o)
	}()
	late := time.NewTimer(time.Until(o.Deadline))
	defer late.Stop()
	select {
	case r := <-done:
		return r
	case <-late.C:
		return p.failed(GapDeadline, errors.New("the tool rules could not be checked in time"), o.Now())
	}
}

// failed is the result if the check did not end: a deny if a fail-closed rule
// could be about the call, and otherwise that the call was not checked.
func (p *progress) failed(gap string, why error, now time.Time) Result {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.result
	if p.rules == nil {
		r.Err = why
		return r
	}
	if p.read && r.Event.Kind == "" {
		return r // no rule is about it
	}
	about := r.Event.Kind
	if !p.loaded {
		about = "" // it could be any rule
	}
	d := toolrule.Decision{Gap: gap}
	if p.rules.blocks(about) {
		d.Outcome, d.Reason = toolrule.Deny, unchecked
		if gap == GapDeadline {
			d.Reason = uncheckedInTime
		}
	} else if !p.read {
		r.Err = why
	}
	r.Unread = !p.read
	r.Outcome, r.Reason = d.Outcome, d.Reason
	if r.Event.Kind != "" {
		r.Decision = p.rules.record(&r.Event, d, now)
	}
	return r
}

func (p *progress) check(o Options) Result {
	fail := func(err error) Result {
		return p.failed(GapError, err, o.Now())
	}
	seed, err := ReadSeed(o.SeedPath, o.Agent)
	if err != nil {
		return fail(err)
	}
	// Until the cache is read, what the seed says counts.
	first, err := onlyClosed(seed, GapMissing)
	if err != nil {
		return fail(err)
	}
	p.set(func() { p.result.Seed, p.rules = seed, first })
	raw, err := io.ReadAll(io.LimitReader(o.In, maxPayload+1))
	if err != nil || len(raw) > maxPayload {
		return fail(errPayload)
	}
	e, err := parse(o.Agent, raw, o.machine)
	if err != nil {
		return fail(err)
	}
	p.set(func() {
		p.result.Event, p.read = *e, true
		p.result.Event.Calls = slices.Clone(e.Calls) // follow changes them
	})
	if e.Kind == "" {
		return Result{Seed: seed, Event: *e}
	}
	r, err := load(seed, o.Cache(seed.Studio), o.Now())
	if err != nil {
		return fail(err)
	}
	p.set(func() { p.rules, p.loaded = r, true })
	// Only now, and only if no rule denies the path as written: to look up where it leads
	// can take until the deadline.
	if !slices.ContainsFunc(e.Calls, func(c toolrule.Call) bool { return c.Path != "" && o.evaluate(r.set, c).Outcome == toolrule.Deny }) {
		e.follow(o.machine)
	}
	if e.Kind == permission.Shell && o.machine.os != "windows" {
		for i := range e.Calls {
			if e.Calls[i].Shell == "" && !o.powerShell() {
				e.Calls[i].Shell = toolrule.POSIX
			}
		}
	}
	d := r.decide(e, o.evaluate)
	out := Result{Seed: seed, Event: *e, Outcome: d.Outcome, Reason: d.Reason, Decision: r.record(e, d, o.Now())}
	return out
}

// unchecked is the reason of a deny because a rule could not be decided, and
// uncheckedFolder the one for GapFolder.
const (
	unchecked       = "A rule that must not be missed could not be checked for this call."
	uncheckedFolder = "A folder search can read files that a rule covers. Search in a named file instead."
	// uncheckedInTime is the one for GapDeadline, and uncheckedPath for GapUnresolved.
	uncheckedInTime = "A rule that must not be missed could not be checked in time for this call, for example because a network folder does not answer."
	uncheckedPath   = "A rule that must not be missed could not be checked, because it is not known where the path in this call leads. It may be on a network share or a mapped network drive."
	// uncheckedHome and uncheckedCwd are for a rule that starts from that folder.
	uncheckedHome  = "A rule that must not be missed starts from your home folder, and it is not known where that folder leads. " + uncheckedStart
	uncheckedCwd   = "A rule that must not be missed starts from the working folder, and it is not known where that folder leads. " + uncheckedStart
	uncheckedStart = "It may be on a network share or a mapped network drive. The policy blocks every call of this kind until the folder is on a local drive."
	// uncheckedServer is the one for GapServer.
	uncheckedServer = "The name of this tool does not say clearly which MCP server it belongs to, and the policy does not allow all that it can be. " +
		"An administrator can allow each of them, or the server can give the tool a name without two underscores: "
)

// decide says what the rules do with an event.
func (r *rules) decide(e *Event, evaluate func(*toolrule.Set, toolrule.Call) toolrule.Decision) toolrule.Decision {
	var all []toolrule.Decision
	for _, c := range e.Calls {
		d := r.lists(c, evaluate(r.set, c))
		if d.Gap != "" && d.Outcome != toolrule.Deny {
			if c := evaluate(r.closed, c); c.Outcome == toolrule.Deny || c.Gap != "" {
				d.Outcome, d.RuleID, d.Reason = toolrule.Deny, "", unchecked
			}
		}
		all = append(all, d)
	}
	d := together(all)
	e.decided = max(0, slices.IndexFunc(all, func(one toolrule.Decision) bool {
		if d.Outcome == "" && d.WouldBe != nil {
			return one.WouldBe != nil && one.WouldBe.Outcome == d.WouldBe.Outcome && one.WouldBe.RuleID == d.WouldBe.RuleID
		}
		return one.Outcome == d.Outcome && one.RuleID == d.RuleID
	}))
	if e.Kind == permission.MCP {
		d = r.server(e, d)
	}
	if e.Gap != "" && r.restricted[e.Kind] || e.Gap != "" && d.Outcome == toolrule.Allow {
		d.Gap = cmp.Or(d.Gap, e.Gap)
		if r.closedKinds[e.Kind] && d.Outcome != toolrule.Deny {
			d.Outcome, d.RuleID, d.Reason = toolrule.Deny, "", unchecked
			if e.Gap == GapFolder {
				d.Reason = uncheckedFolder
			}
		}
	}
	if e.Gap != "" && d.Outcome == toolrule.Allow {
		d.Outcome, d.RuleID, d.Reason = "", "", ""
	}
	if e.Gap != "" && d.WouldBe != nil && d.WouldBe.Outcome == toolrule.Allow {
		d.WouldBe = &toolrule.Decision{Gap: e.Gap}
	}
	if d.Outcome == toolrule.Deny && d.Reason == unchecked {
		d.Reason = r.why(e, evaluate)
	}
	d.Gap = cmp.Or(r.gap, d.Gap)
	return d
}

// why is the reason of a deny because a fail-closed rule could not be decided.
// If that is so for any file, the developer has to know that it is the folder.
func (r *rules) why(e *Event, evaluate func(*toolrule.Set, toolrule.Call) toolrule.Decision) string {
	// The kind and the folders are the same for all calls.
	if len(e.Calls) > 0 && e.Calls[0].Path != "" {
		c, root := e.Calls[0], "/"
		if c.OS == "windows" {
			root = "C:/"
		}
		// A file and folders whose place is known, but for one of the folders.
		home := toolrule.Call{Kind: c.Kind, OS: c.OS, Path: root + "file", Cwd: root + "cwd", Home: c.Home, ResolvedHome: c.ResolvedHome}
		if evaluate(r.closed, home).Gap != "" {
			return uncheckedHome
		}
		cwd := toolrule.Call{Kind: c.Kind, OS: c.OS, Path: root + "file", Cwd: c.Cwd, ResolvedCwd: c.ResolvedCwd, Home: root + "home"}
		if evaluate(r.closed, cwd).Gap != "" {
			return uncheckedCwd
		}
	}
	if e.Gap == GapUnresolved {
		return uncheckedPath
	}
	return unchecked
}

// server gives d a reason of its own if the policy's lists deny only some of the
// servers that the tool can belong to.
func (r *rules) server(e *Event, d toolrule.Decision) toolrule.Decision {
	var names []string
	denied := 0
	for _, c := range e.Calls {
		names = append(names, c.Server)
		if r.mcp.Server(c.Server) == toolrule.MCPDenied {
			denied++
		}
	}
	if denied == 0 || denied == len(e.Calls) {
		return d
	}
	reason := uncheckedServer + strings.Join(names, ", ") + "."
	if d.RuleID == MCPRule {
		d.Gap, d.Reason = cmp.Or(d.Gap, GapServer), reason
	}
	if d.WouldBe != nil && d.WouldBe.RuleID == MCPRule {
		would := *d.WouldBe
		would.Gap, would.Reason = cmp.Or(would.Gap, GapServer), reason
		d.WouldBe = &would
	}
	return d
}

// lists adds to d what the policy's lists of MCP servers say about c.
func (r *rules) lists(c toolrule.Call, d toolrule.Decision) toolrule.Decision {
	if c.Kind != permission.MCP {
		return d
	}
	var by toolrule.Decision
	switch r.mcp.Server(c.Server) {
	case toolrule.MCPDenied:
		by = toolrule.Decision{Outcome: toolrule.Deny, RuleID: MCPRule, Reason: "The policy does not allow this MCP server."}
	case toolrule.MCPNotEvaluable:
		by = toolrule.Decision{Gap: toolrule.NotEvaluable}
	default:
		return d
	}
	if r.mcp.Mode == toolrule.LogOnly {
		would := by
		if d.WouldBe != nil {
			would = stricter(*d.WouldBe, by)
		}
		d.WouldBe = &would
		return d
	}
	would := d.WouldBe
	d = stricter(d, by)
	d.WouldBe = would
	return d
}

// rank orders outcomes. An allow counts less than none: something else is not
// allowed.
func rank(o toolrule.Outcome) int {
	switch o {
	case toolrule.Deny:
		return 3
	case toolrule.Ask:
		return 2
	case toolrule.Allow:
		return 0
	}
	return 1
}

// stricter is the decision about something that both a and b are about.
func stricter(a, b toolrule.Decision) toolrule.Decision {
	if rank(b.Outcome) > rank(a.Outcome) {
		a, b = b, a
	}
	a.Gap = cmp.Or(a.Gap, b.Gap)
	return a
}

// together is the decision about a call that does several things.
func together(all []toolrule.Decision) toolrule.Decision {
	if len(all) == 0 {
		return toolrule.Decision{}
	}
	out, would, logged := all[0], toolrule.Decision{}, false
	for i, d := range all {
		w := toolrule.Decision{}
		if d.WouldBe != nil {
			w, logged = *d.WouldBe, true
		}
		if i == 0 {
			would = w
			continue
		}
		out, would = stricter(out, d), stricter(would, w)
	}
	out.WouldBe = nil
	if logged && would != (toolrule.Decision{}) {
		out.WouldBe = &would
	}
	return out
}

// record is d for Studio: one record for each call. What a log-only rule would
// have done is in it if that is more than what the enforced ones did.
func (r *rules) record(e *Event, d toolrule.Decision, now time.Time) *Decision {
	out := &Decision{ID: randomID(), DecidedAt: now.UTC().Truncate(time.Microsecond), SessionID: e.Session, ToolKind: string(e.Kind),
		ToolCallID: fitting(e.ToolUse, toolCallPattern), TurnID: fitting(e.Turn, turnPattern),
		PackID: r.from.PackID, PackVersion: r.from.Version, Gap: d.Gap, call: callKey(e)}
	if e.Kind == permission.MCP && len(e.Calls) > 0 {
		out.MCPServer, out.Tool = e.Calls[e.decided].Server, e.Calls[e.decided].Tool
	}
	by, mode := d, toolrule.Enforce
	if d.WouldBe != nil {
		out.Gap = cmp.Or(d.Gap, d.WouldBe.Gap)
		if d.Outcome == "" || rank(d.WouldBe.Outcome) > max(rank(d.Outcome), 1) {
			by, mode = *d.WouldBe, toolrule.LogOnly
		}
	}
	if by.Outcome != "" {
		out.Outcome, out.RuleID, out.Mode = string(by.Outcome), by.RuleID, string(mode)
	}
	return out
}
