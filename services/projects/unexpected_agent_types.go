package projects

import (
	"cmp"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	// maxUnexpectedAgentTypes is how many agent types of a project are reported
	// per day: a client can declare any name.
	maxUnexpectedAgentTypes = 10
	// maxUnexpectedAgentTypeRows bounds what is read for that.
	maxUnexpectedAgentTypeRows = 1000
)

// UnexpectedAgentType is an agent type that called a project's LLMs although
// the project does not expect it (models.AgentTypeMismatchUnexpected).
type UnexpectedAgentType struct {
	ProjectID   uint
	ProjectName string
	Expected    []string
	AgentType   string // the catalog's id
	// Source is where the type of the latest call came from, or of the latest
	// verified call if there is one.
	Source authidentity.AgentTypeSource
	Calls  int64
	// LastCall is the time (UTC) of the latest call, and AppID its App.
	LastCall time.Time
	AppID    uint
}

// Verified reports whether a call's agent type was verified, not only
// declared by the client or detected from the request.
func (u *UnexpectedAgentType) Verified() bool {
	return (&authidentity.AgentType{ID: u.AgentType, Source: u.Source}).Verified()
}

// UnexpectedAgentTypes lists the unexpected agent types of the calls recorded
// in [r.Start, r.End), without those the project has come to expect since. Of
// each project at most maxUnexpectedAgentTypes per UTC day of LastCall are
// listed, verified ones first, then those seen first. Calls without an agent
// type are not unexpected but unknown, and refused calls have no record.
func UnexpectedAgentTypes(db *gorm.DB, r Range) ([]UnexpectedAgentType, error) {
	var all []models.Project
	if err := db.Select("id", "name", "expected_agent_types").Where("expected_agent_types IS NOT NULL").
		Order("id").Find(&all).Error; err != nil {
		return nil, err
	}
	var out []UnexpectedAgentType
	for _, p := range all {
		if len(p.ExpectedAgentTypes) == 0 {
			continue
		}
		types, err := unexpectedAgentTypesOf(db, p, r)
		if err != nil {
			return nil, err
		}
		out = append(out, types...)
	}
	return out, nil
}

func unexpectedAgentTypesOf(db *gorm.DB, p models.Project, r Range) ([]UnexpectedAgentType, error) {
	rows, err := records(db, r).
		Select("agent_type_id, COALESCE(agent_type_source, ''), app_id, COUNT(*), MAX(time_stamp)").
		Where("project_id = ? AND agent_type_mismatch = ? AND agent_type_id <> ''", p.ID, models.AgentTypeMismatchUnexpected).
		Where(models.NotOwnCallSQL("")).
		Group("agent_type_id, COALESCE(agent_type_source, ''), app_id").
		Order("MAX(CASE WHEN agent_type_source IN ('" + string(authidentity.AgentTypeRegistry) + "', '" + string(authidentity.AgentTypeToken) + "') THEN 0 ELSE 1 END), MIN(time_stamp), agent_type_id").
		Limit(maxUnexpectedAgentTypeRows).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rule := AgentTypeRule{Expected: p.ExpectedAgentTypes}
	var out []UnexpectedAgentType // in the order of the rows
	for rows.Next() {
		u := UnexpectedAgentType{ProjectID: p.ID, ProjectName: p.Name, Expected: p.ExpectedAgentTypes}
		var last any
		if err := rows.Scan(&u.AgentType, &u.Source, &u.AppID, &u.Calls, &last); err != nil {
			return nil, err
		}
		at := timeOf(last)
		if flag, _ := rule.Check(&authidentity.AgentType{ID: u.AgentType, Source: u.Source}); at == nil || flag != models.AgentTypeMismatchUnexpected {
			continue
		}
		u.LastCall = *at
		if u.Source == authidentity.AgentTypeDeclared {
			u.AgentType = cmp.Or(models.DiscoveredAgentTypeID(u.AgentType), u.AgentType)
		}
		i := slices.IndexFunc(out, func(o UnexpectedAgentType) bool { return o.AgentType == u.AgentType })
		if i < 0 {
			out = append(out, u)
			continue
		}
		o := &out[i]
		o.Calls += u.Calls
		if o.Verified() == u.Verified() && u.LastCall.After(o.LastCall) {
			o.Source = u.Source
		}
		if u.LastCall.After(o.LastCall) {
			o.LastCall, o.AppID = u.LastCall, u.AppID
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	perDay := map[string]int{}
	return slices.DeleteFunc(out, func(u UnexpectedAgentType) bool {
		day := u.LastCall.Format(time.DateOnly)
		perDay[day]++
		return perDay[day] > maxUnexpectedAgentTypes
	}), nil
}
