package services

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/claudecode"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/codex"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ManagedSettings is a policy pack version as the settings an agent gets
// from Studio.
type ManagedSettings struct {
	PackID, PackVersion string
	// Settings is a JSON object: for Claude Code its settings, which set
	// something, and for Codex the configuration bundle.
	Settings json.RawMessage
	// Checksum is "sha256:" and the hex SHA-256 of Settings, as Claude Code
	// computes it. Only its served settings have one.
	Checksum string
	// Warnings say what the agent does not do as the policy says, for its user
	// (emit.ForUsers).
	Warnings []emit.Warning
}

// ManagedSettingsService compiles the assigned policy packs for the
// endpoints from which agents get their settings.
type ManagedSettingsService struct {
	db *gorm.DB

	// A published version never changes, so neither does what it compiles to.
	mu       sync.Mutex
	compiled map[managedSettingsKey]*ManagedSettings
	failed   map[managedSettingsKey]error
}

// ErrPolicyNotServable: a policy is in force that cannot be put in the
// agent's settings. It is logged once per version.
var ErrPolicyNotServable = errors.New("the policy cannot be served")

var errNoSettings = errors.New("it compiles to no settings")

type managedSettingsKey struct {
	agentType, packID, version, checksum, studioURL, signInURL string
	delivery                                                   emit.Delivery
	project                                                    string // only with emit.Machine, which can name it
}

// maxCompiledSettings bounds the cache, which starts over when it is full.
const maxCompiledSettings = 256

// NewManagedSettingsService creates a ManagedSettingsService. It caches, so
// a server keeps one.
func NewManagedSettingsService(db *gorm.DB) *ManagedSettingsService {
	return &ManagedSettingsService{db: db, compiled: map[managedSettingsKey]*ManagedSettings{}, failed: map[managedSettingsKey]error{}}
}

// ForClaudeCode returns the settings of the policy in force for Claude Code
// for userID in projectID now; projectID is nil outside any project.
//
// The error is models.ErrAgentPolicyAssignmentNotFound only if no policy is
// assigned. Any other one means that a policy may be in force and cannot be
// served: the client must not hear "no policy" then, because it would run
// without one.
func (s *ManagedSettingsService) ForClaudeCode(projectID *uint, userID uint, studioURL, signInURL string) (*ManagedSettings, error) {
	return s.forAgent(models.AgentTypeClaudeCode, emit.Served, projectID, userID, studioURL, signInURL)
}

// ForClaudeCodeHelper is ForClaudeCode for a policy helper on the machine,
// whose output counts as the machine's own settings file. So these can use a
// token helper, which served settings cannot, and they may be empty.
func (s *ManagedSettingsService) ForClaudeCodeHelper(projectID *uint, userID uint, studioURL, signInURL string) (*ManagedSettings, error) {
	return s.forAgent(models.AgentTypeClaudeCode, emit.Machine, projectID, userID, studioURL, signInURL)
}

// ForCodex is ForClaudeCode for Codex.
func (s *ManagedSettingsService) ForCodex(projectID *uint, userID uint, studioURL, signInURL string) (*ManagedSettings, error) {
	return s.forAgent(models.AgentTypeCodex, emit.Served, projectID, userID, studioURL, signInURL)
}

func (s *ManagedSettingsService) forAgent(agentType string, delivery emit.Delivery, projectID *uint, userID uint, studioURL, signInURL string) (*ManagedSettings, error) {
	a, err := models.ResolveAgentPolicy(s.db, agentType, projectID, userID)
	if err != nil {
		return nil, err
	}
	key := managedSettingsKey{agentType: agentType, packID: a.PackID, version: a.PackVersion, checksum: a.Checksum,
		studioURL: studioURL, signInURL: signInURL, delivery: delivery}
	if delivery == emit.Machine && projectID != nil {
		if key.project, err = projectCode(s.db, *projectID); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	out, failed := s.compiled[key], s.failed[key]
	s.mu.Unlock()
	if out != nil || failed != nil {
		return out, failed
	}
	v, err := getPolicyPackVersion(s.db, a.PackID, a.PackVersion)
	if err != nil {
		return nil, fmt.Errorf("policy pack %q version %s: %w", a.PackID, a.PackVersion, err)
	}
	out, warnings, err := compileManagedSettings(key, v.Content)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if failed := s.failed[key]; failed != nil {
			return nil, failed
		}
		// The reason can quote the policy, which fewer people can read than the log.
		var fields []emit.Field
		var unenforced *emit.UnenforcedError
		var invalid *agentpolicy.ValidationError
		reason := "not translated"
		switch {
		case errors.As(err, &unenforced):
			reason, fields = "locked entries", unenforced.Fields
		case errors.As(err, &invalid):
			reason = "invalid policy"
		case errors.Is(err, errNoSettings):
			reason = "no settings"
		}
		err = fmt.Errorf("policy pack %q version %s: %w", a.PackID, a.PackVersion, ErrPolicyNotServable)
		slog.Error("managed settings: the policy in force cannot be served, so the agent may not start. The policy's preview shows why",
			"agent_type", agentType, "delivery", delivery, "pack_id", a.PackID, "pack_version", a.PackVersion, "reason", reason, "fields", fields)
		if len(s.failed) >= maxCompiledSettings {
			clear(s.failed)
		}
		s.failed[key] = err
		return nil, err
	}
	if other := s.compiled[key]; other != nil {
		return other, nil
	}
	// What the client does not enforce as the policy says. Logged when a
	// version is first served, not on every fetch. The messages can quote the
	// policy, which fewer people can read than the log.
	type logged struct {
		code  emit.WarningCode
		field emit.Field
	}
	seen := map[logged]bool{}
	for _, w := range warnings {
		if w.Message == codex.ServedNeedsKeyring { // true of every policy
			continue
		}
		if seen[logged{w.Code, w.Field}] {
			continue
		}
		seen[logged{w.Code, w.Field}] = true
		msg := "managed settings: the agent does not follow a policy pack in full. The policy's preview has the details"
		if w.Code == emit.WarnRecommended {
			msg = "managed settings: recommendation for a policy pack"
		}
		slog.Warn(msg,
			"agent_type", agentType, "delivery", delivery, "pack_id", a.PackID, "pack_version", a.PackVersion, "code", w.Code, "field", w.Field)
	}
	if len(s.compiled) >= maxCompiledSettings {
		clear(s.compiled)
	}
	s.compiled[key] = out
	return out, nil
}

// managedAgentTypes are the agent types that get their settings from Studio.
var managedAgentTypes = []string{models.AgentTypeClaudeCode, models.AgentTypeCodex}

// checkServable refuses a version that could not be served to an agent type
// under one of assignments, before it is in force there: the agent would not
// start. The error names every such agent type, and what assigns it.
//
// An assignment counts even where a more specific one applies instead: once
// that is removed, which checks nothing, this one is in force.
//
// It is about the policy alone, so it does not use this Studio's own URLs.
func checkServable(v *models.PolicyPackVersion, assignments []models.AgentPolicyAssignment) error {
	var refused []string
	wholeProject := false
	for _, t := range managedAgentTypes {
		var where []string
		whole := false
		for _, a := range assignments {
			if a.AgentType != t && a.AgentType != "" {
				continue
			}
			whole = whole || a.AgentType == ""
			where = append(where, assignmentTarget(a))
		}
		if len(where) == 0 {
			continue
		}
		key := managedSettingsKey{agentType: t, delivery: emit.Served, packID: v.PackID, version: v.Version, studioURL: exampleStudio, signInURL: exampleSignIn(t)}
		_, _, err := compileManagedSettings(key, v.Content)
		if err == nil {
			continue
		}
		var compile *emit.CompileError
		if errors.As(err, &compile) {
			err = compile.Err
		}
		const most = 3
		if n := len(where) - most; n > 0 {
			where = append(where[:most], fmt.Sprintf("%d more", n))
		}
		refused = append(refused, fmt.Sprintf("Agent type %s (%s): %v.", t, strings.Join(where, ", "), err))
		wholeProject = wholeProject || whole
	}
	if len(refused) == 0 {
		return nil
	}
	msg := "Nothing was changed, because this policy cannot be used where the pack is assigned. " + strings.Join(refused, " ")
	if wholeProject {
		msg += " An assignment to a whole project covers every agent type. To leave one out, assign the pack per agent type."
	}
	return policyPackInvalid("%s", msg)
}

func assignmentTarget(a models.AgentPolicyAssignment) string {
	switch {
	case a.GroupID != nil:
		return fmt.Sprintf("team %d", *a.GroupID)
	case a.ProjectID == nil:
		return "Studio-wide"
	case a.AgentType == "":
		return fmt.Sprintf("all of project %d", *a.ProjectID)
	}
	return fmt.Sprintf("project %d", *a.ProjectID)
}

func compileManagedSettings(key managedSettingsKey, content string) (*ManagedSettings, []emit.Warning, error) {
	policy, err := agentpolicy.Parse([]byte(content))
	if err != nil {
		return nil, nil, err
	}
	res, err := policyEmitters.Compile(emit.Input{
		Policy: policy, AgentType: key.agentType, Delivery: key.delivery, Project: key.project,
		AgentSlug: models.AgentTypeSlug(key.agentType),
		StudioURL: key.studioURL, SignInURL: key.signInURL,
	})
	if err != nil {
		return nil, nil, err
	}
	out := &ManagedSettings{PackID: key.packID, PackVersion: key.version, Warnings: emit.ForUsers(policy, res.Warnings)}
	if key.agentType == models.AgentTypeCodex {
		// The client shows id and name as the source of a setting.
		out.Settings, err = codex.Bundle(key.packID+"@"+key.version, "Policy "+key.packID+", version "+key.version, res.Files)
		return out, res.Warnings, err
	}
	file := claudecode.ServedFile
	if key.delivery == emit.Machine {
		file = claudecode.ManagedFile
	}
	for _, f := range res.Files {
		if f.Name != file {
			continue
		}
		content := []byte(f.Content)
		var settings map[string]json.RawMessage
		if err := json.Unmarshal(content, &settings); err != nil {
			return nil, nil, err
		}
		if len(settings) == 0 && key.delivery == emit.Served {
			break
		}
		if key.delivery == emit.Served {
			out.Checksum = settingsChecksum(content)
		}
		out.Settings = content
		return out, res.Warnings, nil
	}
	// Settings without content are an error, never served.
	return nil, nil, errNoSettings
}

// settingsChecksum hashes settings, compact JSON with sorted keys. Go
// escapes two characters there that the client does not.
func settingsChecksum(settings []byte) string {
	out := make([]byte, 0, len(settings))
	for i := 0; i < len(settings); i++ {
		if settings[i] != '\\' {
			out = append(out, settings[i])
			continue
		}
		switch rest := settings[i:]; {
		case bytes.HasPrefix(rest, []byte(`\u2028`)):
			out = append(out, "\u2028"...)
			i += 5
		case bytes.HasPrefix(rest, []byte(`\u2029`)):
			out = append(out, "\u2029"...)
			i += 5
		default: // an escape is at least two characters
			out = append(out, rest[:2]...)
			i++
		}
	}
	sum := sha256.Sum256(out)
	return "sha256:" + hex.EncodeToString(sum[:])
}
