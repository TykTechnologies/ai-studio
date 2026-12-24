package services

import (
	"fmt"
	"sort"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// The member App guard (DESIGN section 6): outside the projects service
// (asProjectHost), a member App's assets, project, owner, Workspace,
// budget, period and name do not change, and it is not deleted (remove the
// member instead). Everything else (description, metadata, tracing, team,
// token-auth binding) stays editable. The project columns are also kept by
// the App's update hook (models.keepProjectOnUpdate) and object hooks
// (models.KeepProjectID).

// isMemberApp reports whether the App is a member App (managed by its
// project). A missing App is not: the caller's own lookup reports it.
func (s *Service) isMemberApp(appID uint) (bool, error) {
	var app models.App
	err := s.DB.Select("id", "managed_by_project").Where("id = ?", appID).Limit(1).Find(&app).Error
	if err != nil {
		return false, err
	}
	return app.ManagedByProject, nil
}

// refuseMemberAppChange refuses any change of a member App's assets made
// outside the projects service.
func (s *Service) refuseMemberAppChange(appID uint, o appOptions) error {
	if o.projectHost {
		return nil
	}
	member, err := s.isMemberApp(appID)
	if err != nil {
		return err
	}
	if member {
		return projects.ErrManagedByProject
	}
	return nil
}

// refuseMemberAppUpdate refuses an UpdateApp of a member App, outside the
// projects service, that changes a field the project owns. Fields left as
// stored pass, so a description or metadata change goes through.
func refuseMemberAppUpdate(app *models.App, name string, userID uint, datasourceIDs, llmIDs, toolIDs []uint,
	monthlyBudget *float64, budgetStartDate *time.Time, o appOptions) error {
	if app == nil || !app.ManagedByProject || o.projectHost {
		return nil
	}
	refuse := func(field string) error {
		return projects.ErrManagedByProject.WithMessage(fmt.Sprintf(
			"this App is managed by its project, so its %s cannot be changed here: change the project or the membership instead", field))
	}
	if name != app.Name {
		return refuse("name")
	}
	if userID != app.UserID {
		return refuse("owner")
	}
	if !sameBudget(monthlyBudget, app.MonthlyBudget) {
		return refuse("budget")
	}
	if !sameTime(budgetStartDate, app.BudgetStartDate) {
		return refuse("budget start date")
	}
	if o.budgetPeriod != nil && string(*o.budgetPeriod) != app.BudgetPeriod {
		return refuse("budget period")
	}
	// A member agent's type and minimum assurance are the project's: the
	// gateway enforces min_assurance from them.
	if o.agent != nil {
		if o.agent.AgentType != nil && *o.agent.AgentType != app.AgentType {
			return refuse("agent type")
		}
		if o.agent.MinAssurance != nil && *o.agent.MinAssurance != app.MinAssurance {
			return refuse("minimum assurance")
		}
	}
	ids := func(n int, id func(int) uint) []uint {
		out := make([]uint, n)
		for i := range out {
			out[i] = id(i)
		}
		return out
	}
	for _, c := range []struct {
		field  string
		stored []uint
		next   *[]uint
	}{
		{"datasources", ids(len(app.Datasources), func(i int) uint { return app.Datasources[i].ID }), &datasourceIDs},
		{"LLMs", ids(len(app.LLMs), func(i int) uint { return app.LLMs[i].ID }), &llmIDs},
		{"tools", ids(len(app.Tools), func(i int) uint { return app.Tools[i].ID }), &toolIDs},
		{"model routers", ids(len(app.ModelRouters), func(i int) uint { return app.ModelRouters[i].ID }), o.modelRouterIDs},
		{"semantic routers", ids(len(app.SemanticRouters), func(i int) uint { return app.SemanticRouters[i].ID }), o.semanticRouterIDs},
	} {
		if c.next != nil && !sameIDSet(c.stored, *c.next) {
			return refuse(c.field)
		}
	}
	return nil
}

// refuseMemberAppSetChange refuses replacing a member App's MCP servers or
// plugin resources of one type with a different set outside the projects
// service; the same set (a full-object update repeating it) passes.
func (s *Service) refuseMemberAppSetChange(appID uint, o appOptions, current func() ([]string, error), next []string) error {
	if o.projectHost {
		return nil
	}
	member, err := s.isMemberApp(appID)
	if err != nil || !member {
		return err
	}
	cur, err := current()
	if err != nil {
		return err
	}
	if !sameStringSet(cur, next) {
		return projects.ErrManagedByProject
	}
	return nil
}

func sameIDSet(a, b []uint) bool {
	as, bs := uniqueUintIDs(a), uniqueUintIDs(b)
	if len(as) != len(bs) {
		return false
	}
	sort.Slice(as, func(i, j int) bool { return as[i] < as[j] })
	sort.Slice(bs, func(i, j int) bool { return bs[i] < bs[j] })
	for i := range as {
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}

func sameStringSet(a, b []string) bool {
	set := map[string]bool{}
	for _, v := range a {
		set[v] = true
	}
	other := map[string]bool{}
	for _, v := range b {
		if !set[v] {
			return false
		}
		other[v] = true
	}
	return len(set) == len(other)
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func uintStrings(ids []uint) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = fmt.Sprint(id)
	}
	return out
}

// CheckMemberAppResources refuses, before anything is written, a
// full-object update of a member App that would change its MCP servers
// (nil: not set by the update) or the instances of a plugin resource type
// it names. Repeating the stored sets passes. Ordinary Apps always pass.
func (s *Service) CheckMemberAppResources(appID uint, mcpServerIDs *[]uint, plugins []PluginResourceSelection) error {
	if mcpServerIDs != nil {
		if err := s.refuseMemberAppSetChange(appID, appOptions{}, func() ([]string, error) {
			var bound []uint
			err := s.DB.Table("app_mcp_servers").Where("app_id = ?", appID).Pluck("mcp_server_id", &bound).Error
			return uintStrings(bound), err
		}, uintStrings(*mcpServerIDs)); err != nil {
			return err
		}
	}
	for _, pr := range plugins {
		prt, err := s.GetPluginResourceTypeByPluginAndSlug(pr.PluginID, pr.ResourceTypeSlug)
		if err != nil {
			// Unknown types are refused by the update itself; a member
			// App holds none, so naming one is a change.
			if member, merr := s.isMemberApp(appID); merr == nil && member {
				return projects.ErrManagedByProject
			}
			continue
		}
		if err := s.refuseMemberAppSetChange(appID, appOptions{}, func() ([]string, error) {
			var bound []string
			err := s.DB.Model(&models.AppPluginResource{}).Where("app_id = ? AND plugin_resource_type_id = ?", appID, prt.ID).
				Pluck("instance_id", &bound).Error
			return bound, err
		}, pr.InstanceIDs); err != nil {
			return err
		}
	}
	return nil
}

// errMemberAppKey refuses switching a member App's key outside the
// projects service: it follows the membership (suspend, reactivate or
// remove the member instead).
var errMemberAppKey = projects.ErrManagedByProject.WithMessage(
	"this App is managed by its project, so its key is switched on and off with the membership: suspend, reactivate or remove the member instead")

// refuseMemberCredential refuses a change, through the credentials API or
// service, to the credential of a member App or to a personal key.
func (s *Service) refuseMemberCredential(credentialID uint) error {
	var personal int64
	if err := s.DB.Model(&models.Credential{}).Where("id = ? AND kind = ?", credentialID, models.CredentialKindPersonal).
		Count(&personal).Error; err != nil {
		return err
	}
	if personal > 0 {
		return errPersonalKey
	}
	var n int64
	if err := s.DB.Model(&models.App{}).Where("credential_id = ? AND managed_by_project = ?", credentialID, true).
		Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return errMemberAppKey
	}
	return nil
}
