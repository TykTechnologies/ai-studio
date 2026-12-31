package services

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// Member Apps (DESIGN D5, section 6): the App a user gets on joining a
// project. Its name, owner, Workspace, assets, budget and period follow the
// project and the membership, so only the projects service changes them,
// through the calls below (projects.MemberApps). Every other path refuses
// with projects.ErrManagedByProject (refuseMemberAppChange).

// asProjectHost marks a change made by the projects service itself, which
// the member App guard lets through.
func asProjectHost() AppOption {
	return func(o *appOptions) { o.projectHost = true }
}

// asMemberApp makes a new App the member App of a project: project_id and
// managed_by_project are written on its insert, and it gets no default
// budget (a nil allocation is no limit).
func asMemberApp(projectID uint) AppOption {
	return func(o *appOptions) {
		o.projectHost = true
		o.memberProjectID = &projectID
	}
}

// memberAppAssets is a project asset set split by kind, as the App calls
// take it.
type memberAppAssets struct {
	llms, tools, datasources, mcpServers, modelRouters, semanticRouters []uint
	plugins                                                             []PluginResourceSelection
}

func splitMemberAppAssets(assets []projects.Asset) (memberAppAssets, error) {
	var out memberAppAssets
	index := map[[2]string]int{}
	for _, a := range assets {
		if a.Type == models.ProjectAssetPluginResource {
			pid, slug, inst, err := projects.ParsePluginAssetID(a.ID)
			if err != nil {
				return out, err
			}
			k := [2]string{fmt.Sprint(pid), slug}
			i, ok := index[k]
			if !ok {
				i = len(out.plugins)
				index[k] = i
				out.plugins = append(out.plugins, PluginResourceSelection{PluginID: pid, ResourceTypeSlug: slug})
			}
			out.plugins[i].InstanceIDs = append(out.plugins[i].InstanceIDs, inst)
			continue
		}
		id, err := projects.AssetUintID(a)
		if err != nil {
			return out, err
		}
		switch a.Type {
		case models.ProjectAssetLLM:
			out.llms = append(out.llms, id)
		case models.ProjectAssetTool:
			out.tools = append(out.tools, id)
		case models.ProjectAssetDatasource:
			out.datasources = append(out.datasources, id)
		case models.ProjectAssetMCPServer:
			out.mcpServers = append(out.mcpServers, id)
		case models.ProjectAssetModelRouter:
			out.modelRouters = append(out.modelRouters, id)
		case models.ProjectAssetSemanticRouter:
			out.semanticRouters = append(out.semanticRouters, id)
		default:
			return out, fmt.Errorf("%w: unknown asset type %q", projects.ErrValidation, a.Type)
		}
	}
	return out, nil
}

// withoutChatOnly is the asset set a member App gets: the project's, without
// its chat-only tools, which no App can hold (projects.Asset.LeftOut says so
// on the project).
func withoutChatOnly(db *gorm.DB, set memberAppAssets) (memberAppAssets, error) {
	chatOnly, err := projects.ChatOnlyTools(db, set.tools)
	if err != nil {
		return set, err
	}
	tools := make([]uint, 0, len(set.tools))
	for _, id := range set.tools {
		if !chatOnly[id] {
			tools = append(tools, id)
		}
	}
	set.tools = tools
	return set, nil
}

// requireLive refuses, with refusal and the asset, a set that holds a deleted
// one. The projects service leaves the assets that are already deleted out of
// a new member's set, so there this catches one deleted since it read the
// set. Plugin resources are the caller's to check.
func (set memberAppAssets) requireLive(db *gorm.DB, refusal error) error {
	for _, ref := range []struct {
		assetType string
		kind      ExternalKind
		ids       []uint
	}{
		{models.ProjectAssetLLM, ExternalKindLLM, set.llms},
		{models.ProjectAssetTool, ExternalKindTool, set.tools},
		{models.ProjectAssetDatasource, ExternalKindDatasource, set.datasources},
		{models.ProjectAssetMCPServer, "mcp_server", set.mcpServers},
		{models.ProjectAssetModelRouter, "model_router", set.modelRouters},
		{models.ProjectAssetSemanticRouter, "semantic_router", set.semanticRouters},
	} {
		if err := RequireLiveIDs(db, ref.kind, ref.ids); err != nil {
			var unknown *ErrUnknownReferences
			if errors.As(err, &unknown) {
				return fmt.Errorf("%w: a member App cannot get the project's assets: %s %s no longer exists",
					refusal, ref.assetType, strings.Join(unknown.Missing, ", "))
			}
			return err
		}
	}
	return nil
}

// memberAppRefusal turns the App service's refusal of the project's asset
// set (an asset that changed since it joined the project) into
// projects.ErrConflict with the reason, so the caller answers it as a
// refusal and not as a failure. Any other error is returned as it is.
func memberAppRefusal(err error) error {
	if errors.Is(err, ErrResourceNotAppGranted) || errors.Is(err, ERRPrivacyScoreMismatch) ||
		errors.Is(err, ErrModelRouterNotVisible) || errors.Is(err, ErrSemanticRouterNotVisible) {
		return fmt.Errorf("%w: a member App cannot get the project's assets: %w", projects.ErrConflict, err)
	}
	return err
}

// memberAppSet is the set one member App gets, refusing (as memberAppRefusal
// does) a deleted asset, and a plugin resource whose type is gone with its
// plugin.
func (s *Service) memberAppSet(assets []projects.Asset) (memberAppAssets, error) {
	set, err := splitMemberAppAssets(assets)
	if err != nil {
		return set, err
	}
	if set, err = withoutChatOnly(s.DB, set); err != nil {
		return set, err
	}
	if err := set.requireLive(s.DB, projects.ErrConflict); err != nil {
		return set, err
	}
	for _, pr := range set.plugins {
		if _, err := s.GetPluginResourceTypeByPluginAndSlug(pr.PluginID, pr.ResourceTypeSlug); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return set, fmt.Errorf("%w: a member App cannot get the project's assets: resource type %q of plugin %d no longer exists",
					projects.ErrConflict, pr.ResourceTypeSlug, pr.PluginID)
			}
			return set, err
		}
	}
	return set, nil
}

func memberAppOptions(spec projects.MemberAppSpec, set memberAppAssets) ([]AppOption, error) {
	period, err := budget.ParsePeriodKind(spec.BudgetPeriod)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", projects.ErrValidation, err)
	}
	return []AppOption{
		WithModelRouters(set.modelRouters),
		WithSemanticRouters(set.semanticRouters),
		WithAppBudgetPeriod(period),
	}, nil
}

func memberAppDescription(spec projects.MemberAppSpec) string {
	if spec.Agent != nil {
		return fmt.Sprintf("Managed by project %d: created when the agent was added to the project.", spec.ProjectID)
	}
	return fmt.Sprintf("Managed by project %d: created when its owner joined the project.", spec.ProjectID)
}

// CreateMemberApp creates the member App of spec: in the project's
// Workspace, with the project's assets (withoutChatOnly), the member's
// allocation as its budget and the project's period, approved (credential
// active). License limits apply (GuardAppCreate, never the self-service
// quota: the project is administrator-made). A failure after the insert
// removes the App again.
func (s *Service) CreateMemberApp(ctx context.Context, spec projects.MemberAppSpec) (*models.App, error) {
	if spec.Agent == nil {
		if err := s.refuseWithoutAccount(spec.OwnerID); err != nil {
			return nil, err
		}
	}
	set, err := s.memberAppSet(spec.Assets)
	if err != nil {
		return nil, err
	}
	opts, err := memberAppOptions(spec, set)
	if err != nil {
		return nil, err
	}
	opts = append(opts, WithAppWorkspace(spec.WorkspaceID), asMemberApp(spec.ProjectID))
	if spec.Agent != nil {
		agentType, minAssurance := spec.Agent.AgentType, spec.Agent.MinAssurance
		opts = append(opts, WithAgent(AgentSpec{AgentType: &agentType, MinAssurance: &minAssurance, OwnedByProject: true}))
	}
	var made createdApp
	opts = append(opts, func(o *appOptions) { o.created = &made })
	undo := func(cause error) (*models.App, error) {
		// Whoever was told of the App is told that it is gone.
		deleted, derr := s.deleteAppIf(ctx, made.id, made.announced, true, nil)
		switch {
		case derr == nil:
			return nil, cause
		case deleted: // the App is gone, a step after its deletion failed
			derr = fmt.Errorf("cleaning up after the removed half-made member App %d: %w", made.id, derr)
		default:
			derr = fmt.Errorf("the half-made member App %d could not be removed and is still there: %w", made.id, derr)
		}
		logger.Errorf("project %d: %v (it was being removed because its creation failed: %v)", spec.ProjectID, derr, cause)
		return nil, errors.Join(cause, derr)
	}
	app, err := s.CreateAppWithResources(spec.Name, memberAppDescription(spec), spec.OwnerID,
		set.datasources, set.llms, set.tools, spec.MonthlyBudget, spec.BudgetStartDate, nil, set.plugins, opts...)
	if err != nil {
		if made.id != 0 { // the App exists, without all of its assets
			return undo(memberAppRefusal(err))
		}
		return nil, memberAppRefusal(err)
	}
	if len(set.mcpServers) > 0 {
		if _, err := s.SetAppMCPServers(app.ID, set.mcpServers, asProjectHost()); err != nil {
			return undo(err)
		}
	}
	if err := s.activateAppCredential(ctx, app.ID, true, approvesAnyAgent); err != nil {
		return undo(err)
	}
	if err := s.refuseMemberKeyWithoutAccount(app); err != nil {
		return undo(err)
	}
	return s.GetAppByID(app.ID)
}

// refuseMemberKeyWithoutAccount refuses to switch on the key of a member
// whose account is disabled or deleted. Disabling an account switches its
// keys off, but a membership that could not be ended then may still be
// active. An agent's key does not follow its owner's account.
//
// It is called before the key is switched on and again afterwards, for an
// account disabled in between. On Postgres it waits for a transaction that
// is disabling or deleting the account (both lock its row first): one that
// starts after this check finds the key and switches it off.
func (s *Service) refuseMemberKeyWithoutAccount(app *models.App) error {
	if app.Kind != models.AppKindProjectMember {
		return nil
	}
	return s.refuseWithoutAccount(app.UserID)
}

// refuseWithoutAccount is refuseMemberKeyWithoutAccount for the member userID.
func (s *Service) refuseWithoutAccount(userID uint) error {
	q := s.DB
	if q.Dialector.Name() == "postgres" {
		q = q.Clauses(clause.Locking{Strength: "SHARE"})
	}
	var users []models.User
	if err := q.Unscoped().Select("id", "name", "email", "disabled", "deleted_at").
		Where("id = ?", userID).Limit(1).Find(&users).Error; err != nil {
		return err
	}
	if len(users) == 0 {
		return fmt.Errorf("%w: the account of user %d no longer exists, so their key stays off: remove them from the project",
			projects.ErrConflict, userID)
	}
	u := users[0]
	name := u.Name
	if name == "" {
		name = u.Email
	}
	switch {
	case u.DeletedAt.Valid:
		return fmt.Errorf("%w: the account of %s (user %d) is deleted, so their key stays off: remove them from the project",
			projects.ErrConflict, name, u.ID)
	case u.Disabled:
		return fmt.Errorf("%w: the account of %s (user %d) is disabled, so their key stays off: remove them from the project or enable the account",
			projects.ErrConflict, name, u.ID)
	}
	return nil
}

// SyncMemberApp brings a member App in line with spec (name, owner,
// assets, budget, period, start date). Plugin resource types the set no
// longer holds are cleared.
func (s *Service) SyncMemberApp(_ context.Context, appID uint, spec projects.MemberAppSpec) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}
	if !app.ManagedByProject {
		return fmt.Errorf("%w: App %d is not a member App", projects.ErrConflict, appID)
	}
	set, err := s.memberAppSet(spec.Assets)
	if err != nil {
		return err
	}
	opts, err := memberAppOptions(spec, set)
	if err != nil {
		return err
	}
	opts = append(opts, asProjectHost())
	if _, err := s.UpdateAppWithResources(appID, spec.Name, app.Description, spec.OwnerID,
		set.datasources, set.llms, set.tools, spec.MonthlyBudget, spec.BudgetStartDate, app.Metadata, set.plugins, opts...); err != nil {
		return memberAppRefusal(err)
	}
	keep := map[uint]bool{}
	for _, pr := range set.plugins {
		prt, err := s.GetPluginResourceTypeByPluginAndSlug(pr.PluginID, pr.ResourceTypeSlug)
		if err != nil {
			return err
		}
		keep[prt.ID] = true
	}
	var bound []uint
	if err := s.DB.Model(&models.AppPluginResource{}).Where("app_id = ?", appID).
		Distinct().Pluck("plugin_resource_type_id", &bound).Error; err != nil {
		return err
	}
	for _, typeID := range bound {
		if keep[typeID] {
			continue
		}
		if err := s.SetAppPluginResources(appID, typeID, nil, asProjectHost()); err != nil {
			return err
		}
	}
	if _, err := s.SetAppMCPServers(appID, set.mcpServers, asProjectHost()); err != nil {
		return err
	}
	return nil
}

// SetMemberAppBudget sets a member App's monthly budget (the member's
// allocation; nil: no limit) and period, keeping everything else.
func (s *Service) SetMemberAppBudget(_ context.Context, appID uint, monthlyBudget *float64, period string) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}
	if !app.ManagedByProject {
		return fmt.Errorf("%w: App %d is not a member App", projects.ErrConflict, appID)
	}
	kind, err := budget.ParsePeriodKind(period)
	if err != nil {
		return fmt.Errorf("%w: %w", projects.ErrValidation, err)
	}
	if sameBudget(app.MonthlyBudget, monthlyBudget) && app.BudgetPeriod == string(kind) {
		return nil
	}
	ids := func(n int, id func(int) uint) []uint {
		out := make([]uint, n)
		for i := range out {
			out[i] = id(i)
		}
		return out
	}
	_, err = s.UpdateApp(appID, app.Name, app.Description, app.UserID,
		ids(len(app.Datasources), func(i int) uint { return app.Datasources[i].ID }),
		ids(len(app.LLMs), func(i int) uint { return app.LLMs[i].ID }),
		ids(len(app.Tools), func(i int) uint { return app.Tools[i].ID }),
		monthlyBudget, app.BudgetStartDate, app.Metadata, WithAppBudgetPeriod(kind), asProjectHost())
	if err != nil {
		return err
	}
	s.budgetsChanged()
	return nil
}

// SetMemberAppActive turns a member App's credential on (clearing its
// suspension reason) or off with reason. An agent member's status changes
// with it, in one transaction (changeAppKey); a revoked agent stays
// revoked, and one an administrator suspended is switched on only for an
// administrator (WithAgentStatusByAdmin; ErrAgentAdminHold otherwise).
func (s *Service) SetMemberAppActive(ctx context.Context, appID uint, active bool, reason string) error {
	return s.SyncMCPGrantsOnce(ctx, func(ctx context.Context) error {
		return s.setMemberAppActive(ctx, appID, active, reason)
	})
}

func (s *Service) setMemberAppActive(ctx context.Context, appID uint, active bool, reason string) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}
	if !app.ManagedByProject {
		return fmt.Errorf("%w: App %d is not a member App", projects.ErrConflict, appID)
	}
	if active {
		if err := s.refuseMemberKeyWithoutAccount(app); err != nil {
			return err
		}
		if err := s.switchMemberApp(ctx, app, models.AgentStatusActive, appKeyState{active: true}, true); err != nil {
			return err
		}
		if err := s.refuseMemberKeyWithoutAccount(app); err != nil {
			// Off again, with the reason it had before.
			prev := cmp.Or(app.Credential.SuspendedReason, models.CredentialSuspendedMembershipRemoved)
			return errors.Join(err, s.switchMemberApp(ctx, app, models.AgentStatusSuspended, appKeyState{reason: prev}, true))
		}
		return nil
	}
	// A new member waiting for approval was never in use: the membership's
	// own pending record says so.
	audited := reason != models.CredentialSuspendedPendingApproval
	return s.switchMemberApp(ctx, app, models.AgentStatusSuspended, appKeyState{reason: reason}, audited)
}

// RevokeMemberAgent revokes an agent member's App (agent_status revoked,
// final) and switches its credential off (membership_removed).
func (s *Service) RevokeMemberAgent(ctx context.Context, appID uint) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}
	if !app.ManagedByProject || !app.IsAgent() {
		return fmt.Errorf("%w: App %d is not an agent member App", projects.ErrConflict, appID)
	}
	return s.switchMemberApp(ctx, app, models.AgentStatusRevoked, appKeyState{reason: models.CredentialSuspendedMembershipRemoved}, true)
}

// switchMemberApp stores a member App's key state and, for an agent, its
// status, and tells the edges. audited records the status change.
func (s *Service) switchMemberApp(ctx context.Context, app *models.App, status string, next appKeyState, audited bool) error {
	statusChanged, previous := false, ""
	err := s.changeAppKey(app.ID, func(tx *gorm.DB, app *models.App, key *models.Credential) (_ *appKeyState, err error) {
		if key == nil {
			return nil, errNoAppCredential
		}
		if !app.IsAgent() {
			return &next, nil
		}
		if app.AgentStatus == models.AgentStatusRevoked && !next.active {
			// A revoked agent's key keeps its final reason.
			return &appKeyState{reason: models.CredentialSuspendedMembershipRemoved}, nil
		}
		if previous, err = writeAgentStatus(tx, app, status, agentStatusByAdmin(ctx) == status); err != nil {
			return nil, err
		}
		statusChanged = true
		return &next, nil
	})
	if err != nil {
		return err
	}
	if statusChanged && audited {
		s.auditAgentStatus(ctx, app.ID, previous, status, audit.ActingUserFrom(ctx), true)
	}
	defer s.syncAppMCPGrantsIn(ctx, app.ID)
	if next.active {
		err = s.appActivated(app.ID)
	} else {
		err = s.afterAppKeyChange(app, true)
	}
	// The status is stored even if ending the App's tokens failed: the
	// edges are told either way.
	if statusChanged {
		s.agentStatusChanged(app.ID)
	}
	return err
}

type agentStatusByAdminKey struct{}

// WithAgentStatusByAdmin says in ctx that an administrator moves an agent
// member to status (models.AgentStatusActive or AgentStatusSuspended): the
// suspension is then an administrator's hold (AgentAdminHoldFlag), and the
// reactivation lifts one. Without it the change is the project Lead's, or
// follows from something else. It counts for that status only: a change the
// other way made in the same call (undoing it) is not the administrator's.
func WithAgentStatusByAdmin(ctx context.Context, status string) context.Context {
	return context.WithValue(ctx, agentStatusByAdminKey{}, status)
}

func agentStatusByAdmin(ctx context.Context) string {
	status, _ := ctx.Value(agentStatusByAdminKey{}).(string)
	return status
}

// HoldAgentMember places an administrator's hold on an agent member that is
// suspended already, whoever suspended it: suspending the member again
// changes no status, so no hold comes with it. It answers ErrConflict if the
// agent is not suspended any more.
func (s *Service) HoldAgentMember(_ context.Context, appID uint) error {
	return s.changeAppKey(appID, func(tx *gorm.DB, app *models.App, _ *models.Credential) (*appKeyState, error) {
		if !app.ManagedByProject || !app.IsAgent() {
			return nil, fmt.Errorf("%w: App %d is not an agent member App", projects.ErrConflict, appID)
		}
		if app.AgentStatus != models.AgentStatusSuspended {
			return nil, fmt.Errorf("%w: the agent is %s meanwhile", projects.ErrConflict, app.AgentStatus)
		}
		if AgentUnderAdminHold(app) {
			return nil, nil
		}
		_, err := writeAgentStatus(tx, app, models.AgentStatusSuspended, true)
		return nil, err
	})
}

// agentStatusChanged emits system.app.updated after an agent member App's
// agent_status changed, as SetAgentStatus does: the snapshot's agent
// registry is recomputed on it, so edges see the new status (and are
// marked pending) at once.
func (s *Service) agentStatusChanged(appID uint) {
	if s.SystemEvents == nil {
		return
	}
	app, err := s.GetAppByID(appID)
	if err != nil {
		return
	}
	s.SystemEvents.EmitAppUpdated(app, app.ID, 0)
}

// RotateMemberAppKey gives a member App's credential a new secret; the old
// key stops working at once (rotateCredential tells the edges).
func (s *Service) RotateMemberAppKey(_ context.Context, appID uint) (*models.Credential, error) {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return nil, err
	}
	if !app.ManagedByProject {
		return nil, fmt.Errorf("%w: App %d is not a member App", projects.ErrConflict, appID)
	}
	cred, err := s.GetCredentialByID(app.CredentialID)
	if err != nil {
		return nil, err
	}
	fresh, err := models.NewCredential()
	if err != nil {
		return nil, err
	}
	cred.Secret = fresh.Secret
	if err := s.rotateCredential(cred); err != nil {
		return nil, err
	}
	return s.GetCredentialByID(cred.ID)
}

// budgetsChanged drops cached budget figures and settings here and on the
// other replicas after a budget changed.
func (s *Service) budgetsChanged() {
	s.ClearBudgetBehaviours()
	if s.Budget != nil {
		s.Budget.ClearCache()
	}
	replicas.Signal(context.Background(), replicas.SignalBudgets)
}

func sameBudget(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// endProjectMemberships removes a disabled or deleted user's project
// memberships (their member Apps' credentials are already off with the
// rest of their Apps). Best effort, logged: the account change stands, and
// the user's keys are off whatever the membership rows say.
func (s *Service) endProjectMemberships(ctx context.Context, userID uint) {
	if err := s.ProjectsService().UserDeactivated(ctx, userID); err != nil {
		logger.Warn(fmt.Sprintf("projects: ending the memberships of user %d: %v", userID, err))
	}
}
