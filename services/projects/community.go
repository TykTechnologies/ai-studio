package projects

import (
	"context"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// ErrHeaderNeedsEnterprise refuses X-Tyk-Project in Community Edition: a
// request that names a project is refused rather than charged to none, so
// attribution never goes missing silently. It carries the
// enterprise_required code with status 400, so it also matches
// ErrEnterpriseFeature (402) under errors.Is: handlers take the status from
// AsError, never from the sentinel they matched.
var ErrHeaderNeedsEnterprise = &Error{Code: CodeEnterpriseRequired, Status: http.StatusBadRequest,
	Message: "X-Tyk-Project needs Enterprise Edition projects"}

// communityService is the Community Edition stub: management calls answer
// ErrEnterpriseFeature; the request-path and lifecycle hooks answer "no
// projects", so existing Apps behave as before.
type communityService struct{}

func newCommunityService() Service { return communityService{} }

func (communityService) Enabled() bool {
	return false
}

func (communityService) GetSettings(_ context.Context) (*models.ProjectSettings, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) UpdateSettings(_ context.Context, _ *models.User, _ models.ProjectSettings) (*models.ProjectSettings, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) RequireProject() bool {
	return false
}

func (communityService) PersonalKeysEnabled() bool {
	return false
}

func (communityService) List(_ context.Context, _ *models.User, _ ListOptions) ([]models.Project, int64, error) {
	return nil, 0, ErrEnterpriseFeature
}

func (communityService) Get(_ context.Context, _ *models.User, _ uint) (*models.Project, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) Create(_ context.Context, _ *models.User, _ ProjectInput) (*models.Project, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) Update(_ context.Context, _ *models.User, _ uint, _ ProjectInput) (*models.Project, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) Delete(_ context.Context, _ *models.User, _ uint) error {
	return ErrEnterpriseFeature
}

func (communityService) Archive(_ context.Context, _ *models.User, _ uint) (*models.Project, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) Unarchive(_ context.Context, _ *models.User, _ uint) (*models.Project, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) ApplyByExternalID(_ context.Context, _ *models.User, _ string, _ ProjectInput) (p *models.Project, created bool, err error) {
	return nil, false, ErrEnterpriseFeature
}

func (communityService) GetRoles(_ context.Context, _ *models.User, _ uint) ([]RoleAssignment, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) SetRoles(_ context.Context, _ *models.User, _ uint, _ []RoleAssignment) ([]RoleAssignment, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) RolesOf(_ context.Context, _ uint) (map[uint]string, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) GetAssets(_ context.Context, _ *models.User, _ uint) ([]Asset, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) SetAssets(_ context.Context, _ *models.User, _ uint, _ []Asset) ([]Asset, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) PreviewAssets(_ context.Context, _ *models.User, _ uint, _ []Asset) (*AssetImpact, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) PendingPush(_ context.Context, _ *models.User, _ uint) (*PendingPush, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) ListInvites(_ context.Context, _ *models.User, _ uint, _ string) ([]models.ProjectInvite, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) Invite(_ context.Context, _ *models.User, _ uint, _ InviteInput) (*models.ProjectInvite, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) ResendInvite(_ context.Context, _ *models.User, _ uint) (*models.ProjectInvite, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) RevokeInvite(_ context.Context, _ *models.User, _ uint) error {
	return ErrEnterpriseFeature
}

func (communityService) MatchEmailInvites(_ context.Context, _ *models.User) error {
	return nil
}

func (communityService) ListMembers(_ context.Context, _ *models.User, _ uint) ([]Member, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) UpdateMember(_ context.Context, _ *models.User, _, _ uint, _ MemberUpdate) (*Member, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) RemoveMember(_ context.Context, _ *models.User, _, _ uint) error {
	return ErrEnterpriseFeature
}

func (communityService) UserDeactivated(_ context.Context, _ uint) error {
	return nil
}

func (communityService) MyInvites(_ context.Context, _ *models.User) ([]models.ProjectInvite, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) AcceptInvite(_ context.Context, _ *models.User, _ uint) (*MyProject, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) DeclineInvite(_ context.Context, _ *models.User, _ uint) error {
	return ErrEnterpriseFeature
}

func (communityService) MyProjects(_ context.Context, _ *models.User) ([]MyProject, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) MyProject(_ context.Context, _ *models.User, _ uint) (*MyProject, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) Leave(_ context.Context, _ *models.User, _ uint) error {
	return ErrEnterpriseFeature
}

func (communityService) MemberKey(_ context.Context, _ *models.User, _ uint) (*Key, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) RotateMemberKey(_ context.Context, _ *models.User, _ uint) (*Key, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) GetPersonalKey(_ context.Context, _ *models.User) (*PersonalKey, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) CreatePersonalKey(_ context.Context, _ *models.User, _ uint) (*PersonalKey, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) RotatePersonalKey(_ context.Context, _ *models.User) (*PersonalKey, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) RevokePersonalKey(_ context.Context, _ *models.User) error {
	return ErrEnterpriseFeature
}

func (communityService) SetDefaultProject(_ context.Context, _ *models.User, _ *uint) (*PersonalKey, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) GetBudgetReport(_ context.Context, _ *models.User, _ uint) (*BudgetReport, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) ResetBudget(_ context.Context, _ *models.User, _ uint) error {
	return ErrEnterpriseFeature
}

func (communityService) Overview(_ context.Context, _ *models.User, _ Range) (*OrgOverview, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) ProjectOverview(_ context.Context, _ *models.User, _ uint, _ Range) (*ProjectOverview, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) MemberUsage(_ context.Context, _ *models.User, _, _ uint, _ Range) (*MemberUsage, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) UserProjects(_ context.Context, _ *models.User, _ uint, _ Range) (*UserProjects, error) {
	return nil, ErrEnterpriseFeature
}

func (communityService) ResolveRequest(_ context.Context, cred *models.Credential, _ *models.App, code string) (*Resolution, error) {
	if cred != nil && cred.Kind == models.CredentialKindPersonal {
		return nil, ErrEnterpriseFeature
	}
	if code != "" {
		return nil, ErrHeaderNeedsEnterprise
	}
	return nil, nil
}

func (communityService) ProjectForApp(_ uint) (p AppProject, ok bool) {
	return AppProject{}, false
}

func (communityService) ClearCache() {}
