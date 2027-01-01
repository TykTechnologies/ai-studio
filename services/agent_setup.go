package services

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/claudecode"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/codex"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/copilot"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/gemini"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gosimple/slug"
)

// setupAgent is a coding agent that a project member can set up from the
// Portal.
type setupAgent struct {
	agentType string
	// formats are the wire formats the agent speaks.
	formats []setupFormat
	// dir is where the agent reads its settings files, by file name.
	dir map[string]string
	// keyEnv is the environment variable for a key that the user sets.
	keyEnv string
	// noOAuth says that the agent has no sign-in of the kind that
	// agentpolicy.CredentialOAuth asks for.
	noOAuth bool
	// noGatewayLogin is the same for agentpolicy.CredentialGatewayLogin.
	noGatewayLogin bool
	// namesModels says that the agent only offers the models in its settings.
	namesModels bool
	// noCommand says that tyk-ai setup does not write the agent's files.
	noCommand bool
	// startCommand starts the agent with a script in dir, "" if the agent's own
	// command does.
	startCommand string
	notice       string
}

// setupFormat is a wire format, as a key of agentpolicy.Gateway.BaseURLs.
type setupFormat struct {
	format string
	// name is how a person reads it, "" for one that only a policy can choose.
	name string
	// paths has, per vendor whose providers speak the format, what comes
	// before and after the provider's slug in the base URL.
	paths map[string][2]string
}

var (
	anthropicFormat = setupFormat{"anthropic", "Anthropic", map[string][2]string{
		string(models.ANTHROPIC): {"/llm/call/", ""},
		string(models.BEDROCK):   {"/anthropic/", ""},
	}}
	openAIFormat = setupFormat{"openai_responses", "OpenAI", map[string][2]string{
		string(models.OPENAI): {"/llm/call/", "/v1"},
	}}
	googleAIFormat = setupFormat{agentpolicy.GoogleAI, "Google AI", map[string][2]string{
		string(models.GOOGLEAI): {"/llm/call/", ""},
	}}
)

const setupNotice = "This setup is not enforced: you can change these settings, and settings from elsewhere can override them. " +
	"Where they have to hold, such as in CI, ask your administrator to install the settings on the machine."

var setupAgents = []setupAgent{
	{
		agentType: models.AgentTypeClaudeCode, formats: []setupFormat{anthropicFormat},
		dir:    map[string]string{claudecode.UserFile: "~/.claude/"},
		keyEnv: "ANTHROPIC_AUTH_TOKEN", noOAuth: true,
		// https://code.claude.com/docs/en/security: a -p session shows no
		// trust dialog.
		notice: setupNotice + " A repository's own settings override yours, including the address that your token and prompts are sent to. " +
			"claude -p does not ask whether you trust a repository, so only run it in repositories that you trust.",
	},
	{
		agentType: models.AgentTypeCodex, formats: []setupFormat{openAIFormat},
		dir:    map[string]string{codex.ConfigFile: "~/.codex/"},
		keyEnv: codex.StaticKeyEnv,
		notice: setupNotice,
	},
	{
		agentType: models.AgentTypeCopilot, formats: []setupFormat{openAIFormat, anthropicFormat, {format: "openai"}},
		dir:    map[string]string{copilot.ProvidersFile: "~/.copilot/", copilot.SettingsFile: "~/.copilot/", copilot.MCPFile: "~/.copilot/"},
		keyEnv: copilot.StaticKeyEnv, noOAuth: true, noGatewayLogin: true, namesModels: true, noCommand: true,
		notice: setupNotice + " It is for Copilot CLI, not for Copilot in an editor.",
	},
	{
		agentType: models.AgentTypeGeminiCLI, formats: []setupFormat{googleAIFormat},
		dir: map[string]string{
			gemini.LauncherFile: "~/.gemini/", gemini.LauncherFileWindows: "~/.gemini/", gemini.SettingsFile: "~/.gemini/", gemini.PoliciesFile: "~/.gemini/",
		},
		keyEnv: gemini.StaticKeyEnv, noOAuth: true, noGatewayLogin: true, noCommand: true,
		startCommand: "sh ~/.gemini/" + gemini.LauncherFile,
		notice: setupNotice + " Gemini CLI reads the gateway's address from an environment variable, which you can change. " +
			"Always start it with the script from this setup: started in any other way, it sends your prompts to Google.",
	},
}

// AgentSetupInput says for whom and where a setup is.
type AgentSetupInput struct {
	// ProjectID and ProjectCode (what X-Tyk-Project carries) are the
	// project's, and empty for the setup of an App.
	ProjectID   uint
	ProjectCode string
	// UserID is who sets the agent up: the policy may be that of a team.
	UserID uint
	// ProviderIDs are the model providers that the project or the App may use.
	ProviderIDs []uint
	// ProviderID is the one the user picked, 0 for none.
	ProviderID uint
	// GatewayURL is the gateway's public base URL, "" if it is not known.
	GatewayURL string
	StudioURL  string
	SignInURL  func(agentType string) string
	// NoSignIn is for a Studio that offers no sign-in: the user sets a key.
	NoSignIn bool
}

// SetupProvider is a model provider that an agent can be set up with.
type SetupProvider struct {
	ID      uint   `json:"id"`
	Name    string `json:"name"`
	BaseURL string `json:"base_url"`

	format, defaultModel string
}

// SetupFile is a settings file and where it goes in the user's home.
type SetupFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// SetupPolicy is the assigned policy that a setup follows.
type SetupPolicy struct {
	PackID      string `json:"pack_id"`
	PackVersion string `json:"pack_version"`
	// Locked are the sections that users must not change.
	Locked []string `json:"locked"`
}

// AgentSetup is how one coding agent is set up for a project or an App, in the
// user's own settings. It never holds a key.
type AgentSetup struct {
	AgentType string `json:"agent_type"`
	Name      string `json:"name"`
	// Project is the budget code of the project that the setup is for, "" for
	// an App.
	Project string `json:"project"`
	// Unavailable is why there are no files, "" if there are.
	Unavailable string `json:"unavailable,omitempty"`
	// Providers are those the user can choose from. It is empty if the
	// policy sets the gateway's address.
	Providers []SetupProvider `json:"providers"`
	// ProviderID is the one Files are for. Without it, and with several
	// Providers, the user has to pick one first.
	ProviderID uint `json:"provider_id,omitempty"`
	// Policy is nil if none is assigned.
	Policy *SetupPolicy `json:"policy"`
	Files  []SetupFile  `json:"files"`
	// SetupCommand is the tyk-ai command that signs in and writes Files, "" if
	// there is none.
	SetupCommand string `json:"setup_command,omitempty"`
	// SignInCommand signs the agent in, "" if the agent does that itself.
	SignInCommand string `json:"sign_in_command,omitempty"`
	// StartCommand starts the agent with one of Files, "" if its own command does.
	StartCommand string `json:"start_command,omitempty"`
	// KeyEnv is the environment variable that the user sets to their own key,
	// "" if the agent signs in instead.
	KeyEnv string `json:"key_env,omitempty"`
	// Notice says what the setup does not do. Always show it.
	Notice   string         `json:"notice"`
	Warnings []emit.Warning `json:"warnings"`
}

// HasAgentSetup reports whether AgentSetups has an entry for agentType.
func HasAgentSetup(agentType string) bool {
	return slices.ContainsFunc(setupAgents, func(a setupAgent) bool { return a.agentType == agentType })
}

// AgentSetups returns the setup of every agent that has one. An error is
// about Studio; what stands in the way of one agent is in its Unavailable.
func AgentSetups(db *gorm.DB, in AgentSetupInput) ([]AgentSetup, error) {
	var llms []models.LLM
	if len(in.ProviderIDs) > 0 {
		if err := db.Select("id", "name", "vendor", "default_model").Where("id IN ? AND active = ?", in.ProviderIDs, true).
			Order("name, id").Find(&llms).Error; err != nil {
			return nil, err
		}
	}
	out := make([]AgentSetup, 0, len(setupAgents))
	for _, agent := range setupAgents {
		s, err := agent.setup(db, in, llms)
		if err != nil {
			return nil, fmt.Errorf("setup of %s: %w", agent.agentType, err)
		}
		out = append(out, *s)
	}
	return out, nil
}

func (a setupAgent) setup(db *gorm.DB, in AgentSetupInput, llms []models.LLM) (*AgentSetup, error) {
	out := &AgentSetup{
		AgentType: a.agentType, Name: a.agentType, Project: in.ProjectCode, Notice: a.notice,
		Providers: []SetupProvider{}, Files: []SetupFile{}, Warnings: []emit.Warning{},
	}
	var names []string
	if err := db.Model(&models.CatalogAgentType{}).Where("id = ?", a.agentType).Limit(1).Pluck("name", &names).Error; err != nil {
		return nil, err
	}
	if len(names) > 0 {
		out.Name = names[0]
	}
	policy, assigned, err := setupPolicy(db, a.agentType, in.ProjectID, in.UserID)
	if err != nil {
		return nil, err
	}
	out.Policy = assigned

	_, err = NewSignInClientService(db).Get(a.agentType)
	signIn := err == nil && !in.NoSignIn
	if err != nil && !errors.Is(err, ErrSignInClientNotFound) {
		return nil, err
	}
	// The policy decides. Only what it leaves open and the agent cannot do
	// without is filled in.
	if policy.Credential == nil {
		policy.Credential = &agentpolicy.Credential{Section: agentpolicy.Section{Enforcement: agentpolicy.Default}, Mode: agentpolicy.CredentialHelper}
		if !signIn {
			policy.Credential.Mode = agentpolicy.CredentialStatic
		}
	} else if policy.Credential.Mode != agentpolicy.CredentialStatic && !signIn {
		out.Unavailable = "The policy needs sign-in, which is turned off for " + out.Name + "."
		return out, nil
	}
	mode := policy.Credential.Mode
	if mode == agentpolicy.CredentialOAuth && a.noOAuth || mode == agentpolicy.CredentialGatewayLogin && a.noGatewayLogin {
		instead := "the gateway login or the token helper"
		if a.noGatewayLogin {
			instead = "the token helper"
		}
		out.Unavailable = "The policy asks for a sign-in that " + out.Name + " does not have. Ask your administrator to set " + instead + " in the policy."
		return out, nil
	}
	// After its gateway login, Claude Code sends everything to the sign-in URL.
	signInIsGateway := a.agentType == models.AgentTypeClaudeCode && mode == agentpolicy.CredentialGatewayLogin
	if !signInIsGateway && !a.hasGateway(policy.Gateway) {
		if policy.Gateway != nil && policy.Gateway.Enforcement == agentpolicy.Lock {
			out.Unavailable = "The policy locks the gateway, but has no address for " + out.Name + ". Ask your administrator to add one."
			return out, nil
		}
		if out.Unavailable = a.choose(out, in, llms); out.Unavailable != "" {
			return out, nil
		}
		i := slices.IndexFunc(out.Providers, func(p SetupProvider) bool { return p.ID == out.ProviderID })
		if i < 0 {
			return out, nil
		}
		if policy.Gateway == nil {
			policy.Gateway = &agentpolicy.Gateway{Section: agentpolicy.Section{Enforcement: agentpolicy.Default}}
		}
		if policy.Gateway.BaseURLs == nil {
			policy.Gateway.BaseURLs = map[string]string{}
		}
		p := out.Providers[i]
		policy.Gateway.BaseURLs[p.format] = p.BaseURL
		if a.namesModels {
			nameModel(policy, p.defaultModel)
		}
	}

	input := emit.Input{
		Policy: policy, AgentType: a.agentType, Delivery: emit.User, Project: in.ProjectCode,
		AgentSlug: models.AgentTypeSlug(a.agentType), StudioURL: in.StudioURL, SignInURL: in.SignInURL(a.agentType),
	}
	report, res := reportPolicy(input)
	if res == nil {
		out.Unavailable = "The settings cannot be written: " + emit.RefusalForUsers(policy, report.Refused) + "."
		return out, nil
	}
	for _, w := range emit.ForUsers(policy, report.Warnings) {
		if (mode == agentpolicy.CredentialHelper || mode == agentpolicy.CredentialStatic) && w.Field == "credential.mode" && w.Code == emit.WarnRequires && w.Platform == "" {
			// For administrators only: Notice and KeyEnv have what the user
			// can do, but for what is different on Windows.
			continue
		}
		out.Warnings = append(out.Warnings, w)
	}
	if mode == agentpolicy.CredentialStatic {
		out.KeyEnv = a.keyEnv
	}
	if mode != agentpolicy.CredentialStatic {
		out.Warnings = append(out.Warnings, emit.Warning{Code: emit.WarnRequires, Field: "credential.mode",
			Message: "Sign-in needs a Microgateway address: Studio's embedded gateway does not take sign-in tokens for model requests."})
	} else if signIn {
		out.Warnings = append(out.Warnings, emit.Warning{Code: emit.WarnRecommended, Field: "credential.mode",
			Message: "The policy asks for a long-lived key, although sign-in is available. Ask your administrator whether you can sign in instead."})
	}
	for _, f := range res.Files {
		dir, ok := a.dir[f.Name]
		if !ok {
			return nil, fmt.Errorf("no place for the file %s", f.Name)
		}
		out.Files = append(out.Files, SetupFile{Path: dir + f.Name, Content: f.Content})
	}
	out.StartCommand = a.startCommand
	if mode == agentpolicy.CredentialHelper {
		cmd, err := emit.TokenCommand(input)
		if err != nil {
			return nil, err
		}
		cmd[1] = "login"
		out.SignInCommand = cmd.Shell()
	}
	if signIn && !a.noCommand {
		out.SetupCommand = setupCommand(input, out)
	}
	return out, nil
}

// hasGateway reports whether g has an address that a can use.
func (a setupAgent) hasGateway(g *agentpolicy.Gateway) bool {
	return g != nil && slices.ContainsFunc(a.formats, func(f setupFormat) bool { return g.BaseURLs[f.format] != "" })
}

// nameModel makes model, a provider's default, that of a policy that names
// none, unless the policy denies it.
func nameModel(p *agentpolicy.Policy, model string) {
	if model == "" {
		return
	}
	if p.Models == nil {
		p.Models = &agentpolicy.Models{Section: agentpolicy.Section{Enforcement: agentpolicy.Default}}
	}
	if m := p.Models; m.Allow == nil && m.Default == "" && !slices.Contains(m.Deny, model) {
		m.Default = model
	}
}

// setupCommand is the tyk-ai setup command for s, or "" if Studio's address is
// not one that tyk-ai takes.
func setupCommand(in emit.Input, s *AgentSetup) string {
	cmd, err := emit.TokenCommand(in)
	if err != nil {
		return ""
	}
	cmd = emit.Command{cmd[0], "setup", in.AgentSlug, "--studio", cmd[len(cmd)-1], "--project", in.Project}
	if len(s.Providers) > 1 {
		cmd = append(cmd, "--provider", strconv.FormatUint(uint64(s.ProviderID), 10))
	}
	return cmd.Shell()
}

// choose lists the providers for a, and picks the user's or the only one. It
// returns why there is none.
func (a setupAgent) choose(out *AgentSetup, in AgentSetupInput, llms []models.LLM) string {
	if in.GatewayURL == "" {
		return "The address of the gateway is not configured. Ask your administrator to set PROXY_URL."
	}
	base := strings.TrimRight(in.GatewayURL, "/")
	for _, l := range llms {
		for _, f := range a.formats {
			if p, ok := f.paths[string(l.Vendor)]; ok {
				out.Providers = append(out.Providers, SetupProvider{
					ID: l.ID, Name: l.Name, BaseURL: base + p[0] + slug.Make(l.Name) + p[1], format: f.format, defaultModel: l.DefaultModel,
				})
				break
			}
		}
	}
	switch {
	case len(out.Providers) == 0:
		owner := "project"
		if in.ProjectID == 0 {
			owner = "App"
		}
		var names []string
		for _, f := range a.formats {
			if f.name != "" {
				names = append(names, f.name)
			}
		}
		return fmt.Sprintf("%s needs a model provider with the %s format, and this %s has none.", out.Name, strings.Join(names, " or "), owner)
	case len(out.Providers) == 1:
		out.ProviderID = out.Providers[0].ID
	case slices.ContainsFunc(out.Providers, func(p SetupProvider) bool { return p.ID == in.ProviderID }):
		out.ProviderID = in.ProviderID
	}
	return ""
}

// setupPolicy returns the policy in force for the user's agentType in the
// project, or outside any if projectID is 0. Without one it is the headers that name the
// project, if there is one, and the agent, and Claude Code's hint headers.
func setupPolicy(db *gorm.DB, agentType string, projectID, userID uint) (*agentpolicy.Policy, *SetupPolicy, error) {
	var project *uint
	if projectID != 0 {
		project = &projectID
	}
	a, err := models.ResolveAgentPolicy(db, agentType, project, userID)
	if errors.Is(err, models.ErrAgentPolicyAssignmentNotFound) {
		return &agentpolicy.Policy{SchemaVersion: 1, Headers: &agentpolicy.Headers{
			Section: agentpolicy.Section{Enforcement: agentpolicy.Default}, Project: project != nil, AgentType: true,
			Hints: agentType == models.AgentTypeClaudeCode, // others have none
		}}, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	v, err := getPolicyPackVersion(db, a.PackID, a.PackVersion)
	if err != nil {
		return nil, nil, fmt.Errorf("policy pack %q version %s: %w", a.PackID, a.PackVersion, err)
	}
	policy, err := agentpolicy.Parse([]byte(v.Content))
	if err != nil {
		return nil, nil, fmt.Errorf("policy pack %q version %s: %w", a.PackID, a.PackVersion, agentpolicy.LogError(err))
	}
	return policy, &SetupPolicy{PackID: a.PackID, PackVersion: a.PackVersion, Locked: append([]string{}, policy.Locked()...)}, nil
}
