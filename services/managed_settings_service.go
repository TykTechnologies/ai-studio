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
	// computes it. Codex has none.
	Checksum string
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

type managedSettingsKey struct{ agentType, packID, version, checksum, studioURL, signInURL string }

// maxCompiledSettings bounds the cache, which starts over when it is full.
const maxCompiledSettings = 256

// NewManagedSettingsService creates a ManagedSettingsService. It caches, so
// a server keeps one.
func NewManagedSettingsService(db *gorm.DB) *ManagedSettingsService {
	return &ManagedSettingsService{db: db, compiled: map[managedSettingsKey]*ManagedSettings{}, failed: map[managedSettingsKey]error{}}
}

var servedEmitters = func() *emit.Registry {
	r, err := emit.NewRegistry(claudecode.Emitter{}, codex.Emitter{})
	if err != nil {
		panic(fmt.Sprintf("managed settings: %v", err))
	}
	return r
}()

// ForClaudeCode returns the settings of the policy in force for Claude Code
// in projectID now; projectID is nil outside any project.
//
// The error is models.ErrAgentPolicyAssignmentNotFound only if no policy is
// assigned. Any other one means that a policy may be in force and cannot be
// served: the client must not hear "no policy" then, because it would run
// without one.
func (s *ManagedSettingsService) ForClaudeCode(projectID *uint, studioURL, signInURL string) (*ManagedSettings, error) {
	return s.forAgent(models.AgentTypeClaudeCode, projectID, studioURL, signInURL)
}

// ForCodex is ForClaudeCode for Codex.
func (s *ManagedSettingsService) ForCodex(projectID *uint, studioURL, signInURL string) (*ManagedSettings, error) {
	return s.forAgent(models.AgentTypeCodex, projectID, studioURL, signInURL)
}

func (s *ManagedSettingsService) forAgent(agentType string, projectID *uint, studioURL, signInURL string) (*ManagedSettings, error) {
	a, err := models.ResolveAgentPolicy(s.db, agentType, projectID)
	if err != nil {
		return nil, err
	}
	key := managedSettingsKey{agentType, a.PackID, a.PackVersion, a.Checksum, studioURL, signInURL}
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
		err = fmt.Errorf("policy pack %q version %s: %w: %w", a.PackID, a.PackVersion, ErrPolicyNotServable, err)
		slog.Error("managed settings: the policy in force cannot be served, so the agent may not start",
			"agent_type", agentType, "pack_id", a.PackID, "pack_version", a.PackVersion, "error", err)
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
	// version is first served, not on every fetch. What it needs for the
	// rest to work (WarnRequires) is not that.
	for _, w := range warnings {
		if w.Code == emit.WarnRequires {
			continue
		}
		msg := "managed settings: the agent does not follow a policy pack in full"
		if w.Code == emit.WarnRecommended {
			msg = "managed settings: recommendation for a policy pack"
		}
		slog.Warn(msg,
			"agent_type", agentType, "pack_id", a.PackID, "pack_version", a.PackVersion, "code", w.Code, "field", w.Field, "message", w.Message)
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
	const studio = "https://studio.example.com"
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
		key := managedSettingsKey{agentType: t, packID: v.PackID, version: v.Version, studioURL: studio, signInURL: studio + emit.SignInPath + "/" + models.AgentTypeSlug(t)}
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
	// The project is left out: it only shows in the machine's file.
	res, err := servedEmitters.Compile(emit.Input{
		Policy: policy, AgentType: key.agentType, Delivery: emit.Served,
		AgentSlug: models.AgentTypeSlug(key.agentType),
		StudioURL: key.studioURL, SignInURL: key.signInURL,
	})
	if err != nil {
		return nil, nil, err
	}
	out := &ManagedSettings{PackID: key.packID, PackVersion: key.version}
	if key.agentType == models.AgentTypeCodex {
		// The client shows id and name as the source of a setting.
		out.Settings, err = codex.Bundle(key.packID+"@"+key.version, "Policy "+key.packID+", version "+key.version, res.Files)
		return out, res.Warnings, err
	}
	for _, f := range res.Files {
		if f.Name != claudecode.ServedFile {
			continue
		}
		content := []byte(f.Content)
		var settings map[string]json.RawMessage
		if err := json.Unmarshal(content, &settings); err != nil {
			return nil, nil, err
		}
		if len(settings) == 0 {
			break
		}
		out.Settings, out.Checksum = content, settingsChecksum(content)
		return out, res.Warnings, nil
	}
	// Settings without content are an error, never served.
	return nil, nil, errors.New("it compiles to no settings")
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
