package services

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/claudecode"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/codex"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/copilot"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/gemini"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/grokbuild"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/opencode"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

var policyEmitters = func() *emit.Registry {
	r, err := emit.NewRegistry(claudecode.Emitter{}, codex.Emitter{}, opencode.Emitter{}, grokbuild.Emitter{}, copilot.Emitter{}, gemini.Emitter{})
	if err != nil {
		panic(fmt.Sprintf("agent policies: %v", err))
	}
	return r
}()

// policyDelivery is how agentType gets the policy that is assigned to it. In
// the Community Edition that is only the setup in the Portal.
func policyDelivery(agentType string) emit.Delivery {
	if !config.IsEnterprise() {
		return emit.User
	}
	if slices.Contains(managedAgentTypes, agentType) {
		return emit.Served
	}
	return emit.Machine
}

// AgentPolicyReport is what becomes of a policy in one agent type.
type AgentPolicyReport struct {
	AgentType string        `json:"agent_type"`
	Delivery  emit.Delivery `json:"delivery"`
	// Refused is why this agent type gets no settings. If Studio serves it its
	// settings and the reason is in the policy, not in Studio's own URL, the
	// policy cannot be put in force for it.
	Refused string `json:"refused,omitempty"`
	// Warnings are the differences between the policy and what the agent does.
	Warnings []emit.Warning `json:"warnings"`
	// NotEnforced are those of Warnings about a locked section: the agent does not
	// keep to something in it (not_enforced), or the user can loosen what it
	// forbids (not_lockable). Also those that say that a locked gateway or
	// credential is not locked (exposes).
	NotEnforced []emit.Warning `json:"not_enforced"`
	// MayFail are those of Warnings about a case in which the agent does not
	// work with the policy's settings (may_fail).
	MayFail []emit.Warning `json:"may_fail"`
	// NeedsConfirmation: where the pack is assigned to this agent type, the
	// policy is only put in force if the admin confirms it, because of
	// NotEnforced or MayFail, or because the policy has locks and this agent
	// type gets no settings from it, or needs sign-in without having it.
	NeedsConfirmation bool `json:"needs_confirmation"`
}

// PolicyConfirmationError refuses to put a policy in force until the admin
// confirms the agent types that do not enforce all of it, or may not work
// with it.
type PolicyConfirmationError struct{ Reports []AgentPolicyReport }

func (e *PolicyConfirmationError) Error() string {
	var types []string
	for _, r := range e.Reports {
		types = append(types, r.AgentType)
	}
	return "Nothing was changed. These agent types do not enforce all that the policy locks, or may not work with it: " +
		strings.Join(types, ", ") + ". To use the policy for them anyway, confirm each of these agent types."
}

// reportPolicy compiles in and says what becomes of it. The result is nil if
// it is refused. An error is not about the policy.
func reportPolicy(in emit.Input) (AgentPolicyReport, *emit.Result) {
	r := AgentPolicyReport{AgentType: in.AgentType, Delivery: in.Delivery, Warnings: []emit.Warning{}, NotEnforced: []emit.Warning{}, MayFail: []emit.Warning{}}
	locked := in.Policy.Locked()
	res, err := policyEmitters.Compile(in)
	if err != nil {
		var compile *emit.CompileError
		if errors.As(err, &compile) {
			err = compile.Err
		}
		if errors.Is(err, emit.ErrNoEmitter) {
			err = emit.ErrNoEmitter
		}
		r.Refused = err.Error()
		// Where Studio serves the settings it is refused, confirmed or not.
		r.NeedsConfirmation = len(locked) > 0 && !slices.Contains(managedAgentTypes, in.AgentType)
		return r, nil
	}
	r.Warnings = res.Warnings
	for _, w := range res.Warnings {
		if w.Code == emit.WarnMayFail {
			r.MayFail = append(r.MayFail, w)
		}
		if (w.Code == emit.WarnExposes || w.Code == emit.WarnNotEnforced || unenforced(w.Code) && emit.Restricts(w.Field, in.Policy)) && slices.Contains(locked, w.Field.Section()) {
			r.NotEnforced = append(r.NotEnforced, w)
		}
	}
	r.NeedsConfirmation = r.needsConfirmation()
	return r, res
}

// needsConfirmation is NeedsConfirmation of an agent type with settings.
func (r AgentPolicyReport) needsConfirmation() bool { return len(r.NotEnforced)+len(r.MayFail) > 0 }

// CommunityPolicyNote is what an admin has to know about every policy in the
// Community Edition.
const CommunityPolicyNote = "In the Community Edition, users get the policy through the setup in the Portal, as settings that they can change. " +
	"The setup adds the gateway's address where the policy has none, and users set their own key. " +
	"There is a setup for Claude Code, Codex, GitHub Copilot and Gemini CLI, and none for OpenCode and Grok Build. " +
	"Serving the settings after sign-in, files for managed machines and locks need the Enterprise Edition."

// reportAssigned is reportPolicy for an assigned policy. In the Community
// Edition nobody can sign in, so a policy that needs it is refused, except for
// Grok Build, which gets no credential from a policy.
func reportAssigned(in emit.Input) (AgentPolicyReport, *emit.Result) {
	c := in.Policy.Credential
	if config.IsEnterprise() || c == nil || c.Mode == agentpolicy.CredentialStatic || in.AgentType == grokbuild.AgentType || !slices.Contains(policyEmitters.AgentTypes(), in.AgentType) {
		return reportPolicy(in)
	}
	return AgentPolicyReport{
		AgentType: in.AgentType, Delivery: in.Delivery, Warnings: []emit.Warning{}, NotEnforced: []emit.Warning{}, MayFail: []emit.Warning{},
		Refused:           fmt.Sprintf("the credential mode %q needs sign-in, which needs the Enterprise Edition. Use \"static\", or leave out the credential section.", c.Mode),
		NeedsConfirmation: true,
	}, nil
}

// unenforced says whether a warning with code about a locked restriction
// means that it does not hold.
func unenforced(code emit.WarningCode) bool {
	switch code {
	case emit.WarnNotEnforced:
		return true
	case emit.WarnNotLockable: // the user can loosen it
		return true
	}
	return false
}

// wholeProject says whether a pack is assigned to all agent types of a
// project.
func wholeProject(assignments []models.AgentPolicyAssignment) bool {
	return slices.ContainsFunc(assignments, func(a models.AgentPolicyAssignment) bool { return a.AgentType == "" })
}

// WholeProjectNote is what an admin has to know about a pack that is assigned
// to all agent types of a project. Nobody confirms it, because every project
// has such agent types.
var WholeProjectNote = "The pack is assigned to all agent types of a project, but only these get settings from it: " +
	strings.Join(policyEmitters.AgentTypes(), ", ") + ". Agents of any other type run without them, also where the policy locks something. " +
	notServed(models.AgentTypeCopilot, models.AgentTypeGeminiCLI, models.AgentTypeGrokBuild, models.AgentTypeOpenCode)

// notServed says how agent types get a policy that are not in managedAgentTypes.
func notServed(agentTypes ...string) string {
	its := "its"
	if len(agentTypes) > 1 {
		its = "their"
	}
	names := agentTypes[len(agentTypes)-1]
	if rest := agentTypes[:len(agentTypes)-1]; len(rest) > 0 {
		names = strings.Join(rest, ", ") + " and " + names
	}
	return "AI Studio does not send " + names + " " + its + " settings: install the files for managed machines, and again for each new version."
}

// FirstToolRulesNote is what an admin has to do for the first tool rules of an
// assigned pack.
const FirstToolRulesNote = "This policy now has tool rules, and its current version has none. " +
	"After you publish it, make new files for managed machines and install them on every machine. Until then, its tool rules do not apply there, or not fully."

func hasToolRules(p *agentpolicy.Policy) bool {
	return p.ToolRules != nil && len(p.ToolRules.Rules) > 0
}

// assignedAgentTypes are the agent types that assignments put a policy in
// force for. One for a whole project stands for those with settings; for the
// others there is WholeProjectNote.
func assignedAgentTypes(assignments []models.AgentPolicyAssignment) []string {
	var out []string
	for _, a := range assignments {
		if a.AgentType == "" {
			out = append(out, policyEmitters.AgentTypes()...)
		} else {
			out = append(out, a.AgentType)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Hosts for a compilation that is about the policy alone, and not about the
// addresses of this Studio.
const exampleStudio = "https://studio.example.com"

func exampleSignIn(agentType string) string {
	return exampleStudio + emit.SignInPath + "/" + models.AgentTypeSlug(agentType)
}

// checkConfirmed refuses versions of a pack under assignments with a
// *PolicyConfirmationError, unless every agent type there that needs it for one
// of them is in confirmed. The error has one report per agent type, with what is
// true of any of the versions.
func checkConfirmed(assignments []models.AgentPolicyAssignment, confirmed []string, versions ...*models.PolicyPackVersion) error {
	var missing []AgentPolicyReport
	for _, v := range versions {
		policy, err := agentpolicy.Parse([]byte(v.Content))
		if err != nil {
			return err
		}
		for _, t := range assignedAgentTypes(assignments) {
			if slices.Contains(confirmed, t) {
				continue
			}
			r, _ := reportAssigned(emit.Input{
				Policy: policy, AgentType: t, Delivery: policyDelivery(t),
				AgentSlug: models.AgentTypeSlug(t), StudioURL: exampleStudio, SignInURL: exampleSignIn(t),
			})
			if !r.NeedsConfirmation {
				continue
			}
			if i := slices.IndexFunc(missing, func(m AgentPolicyReport) bool { return m.AgentType == t }); i >= 0 {
				missing[i].add(r)
			} else {
				missing = append(missing, r)
			}
		}
	}
	if len(missing) > 0 {
		return &PolicyConfirmationError{Reports: missing}
	}
	return nil
}

// add puts what another version's report says into r.
func (r *AgentPolicyReport) add(other AgentPolicyReport) {
	r.Refused = cmp.Or(r.Refused, other.Refused)
	for _, l := range []struct {
		to   *[]emit.Warning
		from []emit.Warning
	}{{&r.Warnings, other.Warnings}, {&r.NotEnforced, other.NotEnforced}, {&r.MayFail, other.MayFail}} {
		for _, w := range l.from {
			if !slices.Contains(*l.to, w) {
				*l.to = append(*l.to, w)
			}
		}
	}
}

// PolicyPreviewInput says what to preview of a pack.
type PolicyPreviewInput struct {
	// Policy is a draft. Without one it is Version, or the current version.
	Policy  []byte
	Version string
	// ProjectID is the project that the settings are for, nil for none.
	ProjectID *uint
	// AgentTypes are the ones to show, by default all that have settings and
	// all that the pack is assigned to.
	AgentTypes []string
	// Delivery is by default how each agent type gets an assigned policy.
	Delivery emit.Delivery
	// Platform is as in emit.Input.
	Platform string
	// StudioURL is Studio's base URL, and SignInURL the one of the sign-in for
	// an agent type.
	StudioURL string
	SignInURL func(agentType string) string
}

// AgentPolicyPreview is a policy as the settings of one agent type.
type AgentPolicyPreview struct {
	AgentPolicyReport
	// Assigned: the pack is assigned to this agent type somewhere, so
	// publishing the policy puts it in force there.
	Assigned bool        `json:"assigned"`
	Files    []emit.File `json:"files"`
	// Changes are the differences from the current version. One that is
	// refused, or a missing current version, counts as no settings at all.
	Changes []emit.Change `json:"changes"`
}

// PolicyPreview is what publishing or assigning a policy would do.
type PolicyPreview struct {
	// Version is the one that is shown, "" for a draft, and CurrentVersion the
	// one it is compared with, "" for none.
	Version        string               `json:"version,omitempty"`
	CurrentVersion string               `json:"current_version,omitempty"`
	Checksum       string               `json:"checksum"`
	Agents         []AgentPolicyPreview `json:"agents"`
	// Note is WholeProjectNote, if the pack is assigned that way, after
	// CommunityPolicyNote in the Community Edition, and then
	// FirstToolRulesNote if it applies.
	Note string `json:"note,omitempty"`
}

// Preview compiles a draft or a published version of a pack for each agent
// type and compares it with the pack's current version. It changes nothing.
func (s *PolicyPackService) Preview(id string, in PolicyPreviewInput) (*PolicyPreview, error) {
	pack, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	switch in.Delivery {
	case "", emit.Machine, emit.Served, emit.User:
	default:
		return nil, policyPackInvalid("delivery must be machine, served or user")
	}
	out := &PolicyPreview{CurrentVersion: pack.CurrentVersion, Agents: []AgentPolicyPreview{}}
	doc := in.Policy
	switch {
	case len(doc) > 0 && in.Version != "":
		return nil, policyPackInvalid("give either a policy or a version")
	case len(doc) == 0:
		if out.Version = in.Version; out.Version == "" {
			out.Version = pack.CurrentVersion
		}
		if out.Version == "" {
			return nil, policyPackInvalid("policy pack %q has no published version; give a policy", id)
		}
		v, err := getPolicyPackVersion(s.db, id, out.Version)
		if err != nil {
			return nil, err
		}
		doc = []byte(v.Content)
	}
	content, checksum, err := ValidatePolicy(doc)
	if err != nil {
		return nil, err
	}
	out.Checksum = checksum
	policy, err := agentpolicy.Parse([]byte(content))
	if err != nil {
		return nil, err
	}
	var current *agentpolicy.Policy
	if pack.CurrentVersion != "" {
		v, err := getPolicyPackVersion(s.db, id, pack.CurrentVersion)
		if err != nil {
			return nil, err
		}
		if current, err = agentpolicy.Parse([]byte(v.Content)); err != nil {
			return nil, err
		}
	}
	project := ""
	if in.ProjectID != nil {
		if project, err = projectCode(s.db, *in.ProjectID); err != nil {
			return nil, err
		}
	}
	assignments, err := s.Assignments(id)
	if err != nil {
		return nil, err
	}
	ofTeams, err := s.TeamAssignments(id)
	if err != nil {
		return nil, err
	}
	assignments = append(assignments, ofTeams...)
	assigned, whole := assignedAgentTypes(assignments), wholeProject(assignments)
	if whole {
		out.Note = WholeProjectNote
	}
	if !config.IsEnterprise() {
		out.Note = strings.TrimSpace(CommunityPolicyNote + " " + out.Note)
	}
	if config.IsEnterprise() && len(assignments) > 0 && current != nil && hasToolRules(policy) && !hasToolRules(current) {
		out.Note = strings.TrimSpace(out.Note + " " + FirstToolRulesNote)
	}
	types := in.AgentTypes
	if len(types) == 0 {
		types = append(policyEmitters.AgentTypes(), assigned...)
	}
	types = slices.Clone(types)
	slices.Sort(types)
	for _, t := range slices.Compact(types) {
		if err := requireRow(s.db, &models.CatalogAgentType{}, t, "agent type %q does not exist"); err != nil {
			return nil, err
		}
		input := emit.Input{
			Policy: policy, AgentType: t, Delivery: in.Delivery, Platform: in.Platform, Project: project,
			AgentSlug: models.AgentTypeSlug(t), StudioURL: in.StudioURL, SignInURL: in.SignInURL(t),
		}
		if input.Delivery == "" {
			input.Delivery = policyDelivery(t)
		}
		direct := slices.Contains(assigned, t)
		a := AgentPolicyPreview{Assigned: direct || whole, Files: []emit.File{}}
		var now, before *emit.Result
		if a.AgentPolicyReport, now = reportAssigned(input); now != nil {
			a.Files = now.Files
		}
		if whole && !direct {
			a.NeedsConfirmation = false // out.Note says it
		}
		if input.Policy = current; current != nil {
			_, before = reportAssigned(input)
		}
		a.Changes = emit.Diff(before, now)
		out.Agents = append(out.Agents, a)
	}
	return out, nil
}

// projectCode returns what X-Tyk-Project names the project by.
func projectCode(db *gorm.DB, id uint) (string, error) {
	var codes []string
	if err := db.Model(&models.Project{}).Where("id = ?", id).Limit(1).Pluck("budget_code", &codes).Error; err != nil {
		return "", err
	}
	if len(codes) == 0 {
		return "", policyPackInvalid("project %d does not exist", id)
	}
	return codes[0], nil
}
