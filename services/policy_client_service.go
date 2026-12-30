package services

import (
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// PolicyState compares the policy a client was served with the one that is
// assigned to it now.
type PolicyState string

const (
	// PolicyStateCurrent: the client was served the assigned version.
	PolicyStateCurrent PolicyState = "current"
	// PolicyStatePending: another one is assigned, and the client can be
	// expected to ask for it.
	PolicyStatePending PolicyState = "pending"
	// PolicyStateBehind: the client is in use and has not asked for the
	// policy for longer than it should.
	PolicyStateBehind PolicyState = "behind"
	// PolicyStateNotInUse: another one is assigned, and the client has no
	// valid token.
	PolicyStateNotInUse PolicyState = "not_in_use"
	// PolicyStateUnknown: a policy is assigned, and what the client has is
	// not known.
	PolicyStateUnknown PolicyState = "unknown"
	// PolicyStateNone: no policy is assigned, and the client was served none.
	PolicyStateNone PolicyState = "none"
)

// PolicyStates are all states.
var PolicyStates = []PolicyState{PolicyStateCurrent, PolicyStatePending, PolicyStateBehind, PolicyStateNotInUse, PolicyStateUnknown, PolicyStateNone}

const (
	// policyFetchInterval is how long a client in use can go without asking:
	// Claude Code asks every hour, and Codex keeps its copy for one.
	policyFetchInterval = time.Hour
	policyFetchGrace    = 15 * time.Minute
)

// Notes on what is not known of a client.
const (
	policyNoteNeverAsked   = "This client has not asked Studio for its policy: it has the policy from a file on the machine, or none."
	policyNoteNotPublished = "The assigned policy pack does not exist or has no published version, so it cannot be served."
	policyNoteCodex        = "Codex does not report back: this is the version Studio last sent it."
)

// policyClientState is the state of c at now, where assigned is the policy
// that applies to it now, nil for none.
func policyClientState(c models.PolicyClient, assigned *models.AgentPolicyAssignment, now time.Time) PolicyState {
	switch {
	case assigned != nil && assigned.Invalid:
		return PolicyStateUnknown
	case c.ServedAt == nil && assigned == nil:
		return PolicyStateNone
	case c.ServedAt == nil:
		return PolicyStateUnknown
	case assigned == nil && c.ServedPackID == "":
		return PolicyStateNone
	case assigned != nil && c.ServedPackID == assigned.PackID && c.ServedVersion == assigned.PackVersion:
		return PolicyStateCurrent
	}
	ttl := time.Duration(c.TokenTTLSeconds) * time.Second
	sameAsToken := c.ServedPackID == c.AssignedPackID && c.ServedVersion == c.AssignedVersion
	// A token issued this long after the assignment shows that the client was
	// in use when it should have asked. One that is switched off isn't behind.
	usedSince := !c.TokenIssuedAt.Before(c.AssignedAt.Add(policyFetchInterval))
	if !sameAsToken && usedSince && !now.Before(c.AssignedAt.Add(max(ttl, policyFetchInterval)+policyFetchGrace)) {
		return PolicyStateBehind
	}
	if !now.Before(c.TokenIssuedAt.Add(ttl)) {
		return PolicyStateNotInUse
	}
	return PolicyStatePending
}

// PolicyVersionRef names a version of a policy pack.
type PolicyVersionRef struct {
	PackID  string `json:"pack_id"`
	Version string `json:"version"`
}

func policyVersionRef(packID, version string) *PolicyVersionRef {
	if packID == "" {
		return nil
	}
	return &PolicyVersionRef{packID, version}
}

// PolicyClientStatus is a sign-in of a coding agent and the state of its
// policy.
type PolicyClientStatus struct {
	ID        string      `json:"id"`
	UserID    uint        `json:"user_id"`
	UserName  string      `json:"user_name"`
	UserEmail string      `json:"user_email"`
	AgentType string      `json:"agent_type"`
	ProjectID *uint       `json:"project_id,omitempty"`
	State     PolicyState `json:"state" swaggertype:"string" enums:"current,pending,behind,not_in_use,unknown,none"`
	// Note says why the state is unknown, or what it cannot tell.
	Note string `json:"note,omitempty"`
	// Assigned is the policy that applies now. Its version is empty if the
	// pack has none.
	Assigned *PolicyVersionRef `json:"assigned,omitempty"`
	// AssignedTo is what Assigned is assigned to: the agent type in the
	// project, the project, a team of the user, or the agent type Studio-wide.
	AssignedTo *PolicyTarget `json:"assigned_to,omitempty"`
	// Served is the policy the client last got from Studio.
	Served *PolicyVersionRef `json:"served,omitempty"`
	// ServedVia is "managed_settings", "policy_helper" or "config_bundle".
	ServedVia string `json:"served_via,omitempty"`
	// ServedAt is when the client last asked, to a few minutes.
	ServedAt *time.Time `json:"served_at,omitempty"`
	// ReportedETag is the ETag the client sent with its last request. It is
	// only the client's word, and State does not depend on it.
	ReportedETag string `json:"reported_etag,omitempty"`
	// RulesVersion is the policy version of the tool rules that the client last
	// fetched, "" for no rules. It is null if it never fetched any.
	RulesVersion *string `json:"rules_version"`
	// LastUploadAt is when the client last sent decisions of tool rules, to a
	// few minutes. It is null if it never did.
	LastUploadAt *time.Time `json:"last_upload_at"`
	// LastSeenAt is when the client last asked for its policy or a token.
	LastSeenAt time.Time `json:"last_seen_at"`
}

// PolicyTarget is what a policy is assigned to. Without a project and a team it
// is the agent type Studio-wide.
type PolicyTarget struct {
	AgentType string `json:"agent_type"` // "" is every agent type of the project
	ProjectID *uint  `json:"project_id,omitempty"`
	GroupID   *uint  `json:"group_id,omitempty"`
}

// PolicyClientFilter selects sign-ins. A zero field selects all.
type PolicyClientFilter struct {
	State     PolicyState
	AgentType string
	ProjectID *uint
	UserID    uint
	// PackID is the pack that is assigned or was last served.
	PackID string
}

// ListPolicyClients returns the sign-ins that match f, the one with the
// newest token first, and how many there are. limit 0 is all of them.
func ListPolicyClients(db *gorm.DB, f PolicyClientFilter, offset, limit int) ([]PolicyClientStatus, int, error) {
	now := time.Now()
	q := db.Joins("JOIN users ON users.id = policy_clients.user_id AND users.deleted_at IS NULL").
		Where("policy_clients.expires_at >= ?", now.UTC())
	if f.AgentType != "" {
		q = q.Where("policy_clients.agent_type = ?", f.AgentType)
	}
	if f.ProjectID != nil {
		q = q.Where("policy_clients.project_id = ?", *f.ProjectID)
	}
	if f.UserID != 0 {
		q = q.Where("policy_clients.user_id = ?", f.UserID)
	}
	var rows []models.PolicyClient
	if err := q.Order("policy_clients.token_issued_at DESC, policy_clients.family_id").Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	userIDs := make([]uint, len(rows))
	for i, c := range rows {
		userIDs[i] = c.UserID
	}
	assignedTo, err := models.AgentPolicies(db, userIDs)
	if err != nil {
		return nil, 0, err
	}
	// The state depends on the time and on what is assigned now, so it is
	// not in the query.
	out, total := []PolicyClientStatus{}, 0
	userIDs = nil // now those that are listed
	for _, c := range rows {
		a := assignedTo(c.AgentType, c.ProjectID, c.UserID)
		if f.PackID != "" && c.ServedPackID != f.PackID && (a == nil || a.PackID != f.PackID) {
			continue
		}
		state := policyClientState(c, a, now)
		if f.State != "" && state != f.State {
			continue
		}
		total++
		if total <= offset || limit > 0 && len(out) >= limit {
			continue
		}
		out = append(out, policyClientStatus(c, a, state))
		userIDs = append(userIDs, c.UserID)
	}
	users := map[uint]models.User{}
	slices.Sort(userIDs)
	for ids := range slices.Chunk(slices.Compact(userIDs), 500) {
		var some []models.User
		if err := db.Select("id", "name", "email").Where("id IN ?", ids).Find(&some).Error; err != nil {
			return nil, 0, err
		}
		for _, u := range some {
			users[u.ID] = u
		}
	}
	for i := range out {
		u := users[out[i].UserID]
		out[i].UserName, out[i].UserEmail = u.Name, u.Email
	}
	return out, total, nil
}

func policyClientStatus(c models.PolicyClient, a *models.AgentPolicyAssignment, state PolicyState) PolicyClientStatus {
	s := PolicyClientStatus{ID: c.FamilyID, UserID: c.UserID, AgentType: c.AgentType, ProjectID: c.ProjectID, State: state,
		Served: policyVersionRef(c.ServedPackID, c.ServedVersion), ServedVia: c.ServedVia, ServedAt: c.ServedAt,
		ReportedETag: c.ReportedETag, RulesVersion: c.BundleVersion, LastUploadAt: c.LastUploadAt, LastSeenAt: c.TokenIssuedAt}
	if c.ServedAt != nil && c.ServedAt.After(s.LastSeenAt) {
		s.LastSeenAt = *c.ServedAt
	}
	if a != nil {
		s.Assigned = policyVersionRef(a.PackID, a.PackVersion)
		s.AssignedTo = &PolicyTarget{AgentType: a.AgentType, ProjectID: a.ProjectID, GroupID: a.GroupID}
		if a.Invalid {
			s.Assigned.Version = ""
		}
	}
	switch {
	case a != nil && a.Invalid:
		s.Note = policyNoteNotPublished
	case state == PolicyStateUnknown:
		s.Note = policyNoteNeverAsked
	case c.AgentType == models.AgentTypeCodex && s.Served != nil:
		s.Note = policyNoteCodex
	}
	return s
}

// RecordPolicyServed records that the client of token was served version of
// packID ("" for none), and the ETag it sent. A failure is only logged.
func RecordPolicyServed(db *gorm.DB, token *models.AccessToken, packID, version, via, reportedETag string) {
	if token.FamilyID == "" {
		return
	}
	now := time.Now()
	err := models.SavePolicyClientServed(db, models.PolicyClient{
		FamilyID: token.FamilyID, UserID: token.UserID, AgentType: token.AgentType, ProjectID: token.ProjectID,
		AssignedPackID: token.PolicyID, AssignedVersion: token.PolicyVersion,
		TokenIssuedAt: token.CreatedAt, TokenTTLSeconds: int(token.ExpiresAt.Sub(token.CreatedAt).Round(time.Second).Seconds()),
		ServedPackID: packID, ServedVersion: version, ServedVia: via, ServedAt: &now, ReportedETag: shownETag(reportedETag),
		ExpiresAt: token.ExpiresAt,
	})
	if err != nil {
		slog.Warn("policy status: what a client was served could not be recorded", "agent_type", token.AgentType, "user_id", token.UserID, "error", err)
	}
}

// shownETag is what is kept of a client's If-None-Match: printable ASCII, up
// to the size of the column.
func shownETag(v string) string {
	v = strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, v)
	return v[:min(len(v), 128)]
}

// recordPolicyToken records the token just issued to a sign-in whose agent
// gets its settings from Studio, and drops the sign-ins that have ended. A
// failure is only logged.
func recordPolicyToken(db *gorm.DB, c *models.PolicyClient) {
	if c == nil {
		return
	}
	err := models.SavePolicyClientToken(db, *c)
	if err == nil {
		err = models.DeleteExpiredPolicyClients(db, time.Now())
	}
	if err != nil {
		slog.Warn("policy status: a sign-in could not be recorded", "agent_type", c.AgentType, "user_id", c.UserID, "error", err)
	}
}
