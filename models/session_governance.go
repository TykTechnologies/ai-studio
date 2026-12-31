package models

import (
	"slices"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// SessionGovernance is what the calls of one session say about the rules it ran
// under. Like its usage, it includes the sessions it started, except for
// AgentTypeSources. Most of it is the client's word: AgentTypeSources and a
// policy's Verification say how far it can be trusted.
type SessionGovernance struct {
	// AgentTypeSources is how the agent type of the session's own calls was
	// established (authidentity.AgentTypeSource), without those that have none.
	AgentTypeSources []string
	// VersionFlags and TypeMismatches are those of any call, in the order of
	// their names.
	VersionFlags   []AgentVersionFlag
	TypeMismatches []AgentTypeMismatch
	// Policies are the managed policies the calls named, most used first, and
	// CallsWithoutPolicy is how many named none.
	Policies           []SessionPolicy
	CallsWithoutPolicy int64
	// Repositories are the addresses of the repositories, last used first.
	Repositories []string
	// MorePolicies and MoreRepositories say that there were more than the limit.
	MorePolicies, MoreRepositories bool
}

// SessionPolicy is a managed policy that calls of a session named.
type SessionPolicy struct {
	ID, Version, Verification string
	Calls                     int64
}

// SessionGovernanceOf returns the governance facts of the session with this work
// unit id, with at most limit policies and repositories: clients name both. Like
// SessionUsages it does not check who asks.
func SessionGovernanceOf(db *gorm.DB, workUnitID uint, limit int) (SessionGovernance, error) {
	var out SessionGovernance
	ids := []uint{workUnitID}
	// Older rows have NULL in the columns added later. Few values are possible.
	var facts []struct {
		Own       bool
		Source    string
		Flag      AgentVersionFlag
		Mismatch  AgentTypeMismatch
		HasPolicy bool
		Calls     int64
	}
	err := db.Raw(sessionTreeSQL+`
		SELECT (t.id = t.root_id) AS own, COALESCE(r.agent_type_source, '') AS source, COALESCE(r.agent_version_flag, '') AS flag,
			COALESCE(r.agent_type_mismatch, '') AS mismatch, (COALESCE(r.managed_policy_id, '') <> '') AS has_policy, COUNT(*) AS calls
		`+sessionTreeCallsSQL+`
		GROUP BY 1, 2, 3, 4, 5 ORDER BY 1, 2, 3, 4, 5`, ids).Scan(&facts).Error
	if err != nil {
		return out, err
	}
	named := false
	for _, f := range facts {
		if f.Own {
			out.AgentTypeSources = addNew(out.AgentTypeSources, f.Source)
		}
		out.VersionFlags = addNew(out.VersionFlags, f.Flag)
		out.TypeMismatches = addNew(out.TypeMismatches, f.Mismatch)
		if named = named || f.HasPolicy; !f.HasPolicy {
			out.CallsWithoutPolicy += f.Calls
		}
	}
	slices.Sort(out.VersionFlags)
	slices.Sort(out.TypeMismatches)
	if named {
		err = db.Raw(sessionTreeSQL+`
			SELECT r.managed_policy_id AS id, COALESCE(r.managed_policy_version, '') AS version,
				COALESCE(r.managed_policy_verification, '') AS verification, COUNT(*) AS calls
			`+sessionTreeCallsSQL+` AND r.managed_policy_id <> ''
			GROUP BY 1, 2, 3 ORDER BY 4 DESC, 1, 2, 3 LIMIT ?`, ids, limit+1).Scan(&out.Policies).Error
		if err != nil {
			return out, err
		}
		if len(out.Policies) > limit {
			out.Policies, out.MorePolicies = out.Policies[:limit], true
		}
	}
	err = db.Raw(sessionTreeSQL+`
		SELECT v.url FROM tree t JOIN work_unit_repositories w ON w.work_unit_id = t.id JOIN vcs_repositories v ON v.id = w.repository_id
		GROUP BY v.id, v.url ORDER BY MAX(w.last_seen_at) DESC, v.id LIMIT ?`, ids, limit+1).Scan(&out.Repositories).Error
	if len(out.Repositories) > limit {
		out.Repositories, out.MoreRepositories = out.Repositories[:limit], true
	}
	return out, err
}

// SessionAutonomy returns how the agent says the session with this work unit id
// runs, "" when no call says so: like a Microgateway that holds the session against
// its caps, by the latest of its own calls that says it. AutonomyUnknown doesn't.
func SessionAutonomy(db *gorm.DB, workUnitID uint) (Autonomy, error) {
	var latest []Autonomy
	err := db.Raw(`SELECT r.autonomy FROM work_units t JOIN llm_chat_records r ON `+sessionCallOnSQL+`
		WHERE t.id = ? AND t.type = 'session' AND `+sessionCallWhereSQL+` AND r.autonomy IN ?
		ORDER BY r.time_stamp DESC, r.id DESC LIMIT 1`, workUnitID, []Autonomy{AutonomyInteractive, AutonomySupervised, AutonomyAutonomous}).Scan(&latest).Error
	if err != nil || len(latest) == 0 {
		return "", err
	}
	return latest[0], nil
}

// addNew appends v unless it is "" or there already.
func addNew[T ~string](list []T, v T) []T {
	if v == "" || slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}
