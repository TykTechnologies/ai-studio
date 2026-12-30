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
	// Source is the strongest evidence of the type among the calls: verified,
	// then detected, then declared. SourceCall is the time (UTC) of the latest
	// call with it, and SourceApp the App of that call.
	Source     authidentity.AgentTypeSource
	SourceCall time.Time
	Calls      int64
	// LastCall is the time (UTC) of the latest call, whatever its evidence.
	LastCall time.Time

	recordedAs string // the agent type on SourceCall's record
	start, end time.Time
}

// SourceApp is the id of the App of SourceCall. It is read on its own: grouping
// the calls by App too would fill maxUnexpectedAgentTypeRows with the Apps of
// one agent type.
func (u *UnexpectedAgentType) SourceApp(db *gorm.DB) (uint, error) {
	var ids []uint
	err := unexpectedCalls(db, u.start, u.end).
		Where("project_id = ? AND agent_type_id = ? AND COALESCE(agent_type_source, '') = ?", u.ProjectID, u.recordedAs, string(u.Source)).
		Order("time_stamp DESC").Limit(1).Pluck("app_id", &ids).Error
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	return ids[0], nil
}

// Verified reports whether a call's agent type was verified, not only
// declared by the client or detected from the request.
func (u *UnexpectedAgentType) Verified() bool {
	return (&authidentity.AgentType{ID: u.AgentType, Source: u.Source}).Verified()
}

// evidence ranks Source, the strongest first.
func (u *UnexpectedAgentType) evidence() int {
	switch {
	case u.Verified():
		return 0
	case u.Source == authidentity.AgentTypeDetected:
		return 1
	}
	return 2
}

// UnexpectedAgentTypes lists the unexpected agent types of the calls recorded
// in [start, end) in all projects, without those the project has come to expect
// since. Of each project at most maxUnexpectedAgentTypes per UTC day of LastCall are
// listed, verified ones first, then detected ones, then those
// a client declared, which can be any name; of each, those seen first. Calls without an agent
// type are not unexpected but unknown, and refused calls have no record.
func UnexpectedAgentTypes(db *gorm.DB, start, end time.Time) ([]UnexpectedAgentType, error) {
	var all []models.Project
	if err := db.Select("id", "name", "expected_agent_types").Where("expected_agent_types IS NOT NULL").
		Order("id").Find(&all).Error; err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(p models.Project) bool { return len(p.ExpectedAgentTypes) == 0 })
	if len(all) == 0 {
		return nil, nil
	}
	ids := make([]uint, len(all))
	for i, p := range all {
		ids[i] = p.ID
	}
	// Normally none: then this is the only query on the records.
	var called []uint
	if err := unexpectedCalls(db, start, end).Where("project_id IN ?", ids).Distinct().Pluck("project_id", &called).Error; err != nil {
		return nil, err
	}
	var out []UnexpectedAgentType
	for _, p := range all {
		if !slices.Contains(called, p.ID) {
			continue
		}
		types, err := unexpectedAgentTypesOf(db, p, start, end)
		if err != nil {
			return nil, err
		}
		out = append(out, types...)
	}
	return out, nil
}

// unexpectedCalls reads the chat records only: the summaries of sealed days
// don't have the mismatch. The report is on the last days, which are never
// sealed (services.Service.NotifyUnexpectedAgentTypes).
func unexpectedCalls(db *gorm.DB, start, end time.Time) *gorm.DB {
	return db.Model(&models.LLMChatRecord{}).Where("time_stamp >= ? AND time_stamp < ?", start, end).
		Where(models.UnexpectedAgentTypeSQL + " AND agent_type_id <> ''").
		Where(models.NotOwnCallSQL(""))
}

func unexpectedAgentTypesOf(db *gorm.DB, p models.Project, start, end time.Time) ([]UnexpectedAgentType, error) {
	rows, err := unexpectedCalls(db, start, end).
		Select("agent_type_id, COALESCE(agent_type_source, ''), COUNT(*), MAX(time_stamp)").
		Where("project_id = ?", p.ID).
		Group("agent_type_id, COALESCE(agent_type_source, '')").
		Order("MAX(CASE WHEN agent_type_source IN ('" + string(authidentity.AgentTypeRegistry) + "', '" + string(authidentity.AgentTypeToken) + "') THEN 0 WHEN agent_type_source = '" + string(authidentity.AgentTypeDetected) + "' THEN 1 ELSE 2 END), MIN(time_stamp), agent_type_id").
		Limit(maxUnexpectedAgentTypeRows).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rule := AgentTypeRule{Expected: p.ExpectedAgentTypes}
	var out []UnexpectedAgentType // in the order of the rows
	index := map[string]int{}     // of an agent type in out
	for rows.Next() {
		u := UnexpectedAgentType{ProjectID: p.ID, ProjectName: p.Name, Expected: p.ExpectedAgentTypes, start: start, end: end}
		var last any
		if err := rows.Scan(&u.AgentType, &u.Source, &u.Calls, &last); err != nil {
			return nil, err
		}
		at := timeOf(last)
		if flag, _ := rule.Check(&authidentity.AgentType{ID: u.AgentType, Source: u.Source}); at == nil || flag != models.AgentTypeMismatchUnexpected {
			continue
		}
		u.LastCall, u.SourceCall, u.recordedAs = *at, *at, u.AgentType
		if u.Source == authidentity.AgentTypeDeclared {
			u.AgentType = cmp.Or(models.DiscoveredAgentTypeID(u.AgentType), u.AgentType)
		}
		i, ok := index[u.AgentType]
		if !ok {
			index[u.AgentType], out = len(out), append(out, u)
			continue
		}
		o := &out[i]
		o.Calls += u.Calls
		if by := cmp.Compare(u.evidence(), o.evidence()); by < 0 || by == 0 && u.SourceCall.After(o.SourceCall) {
			o.Source, o.SourceCall, o.recordedAs = u.Source, u.SourceCall, u.recordedAs
		}
		if u.LastCall.After(o.LastCall) {
			o.LastCall = u.LastCall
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
