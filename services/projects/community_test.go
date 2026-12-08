package projects

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// noProjectMethods are the CE methods that answer "no projects" instead of
// ErrEnterpriseFeature: the request path and the lifecycle hooks core code
// calls for every user and App, which must not fail in Community Edition.
var noProjectMethods = map[string]bool{
	"Enabled": true, "RequireProject": true, "PersonalKeysEnabled": true,
	"ProjectForApp": true, "ClearCache": true, "ResolveRequest": true,
	"MatchEmailInvites": true, "UserDeactivated": true,
}

// Every other method answers ErrEnterpriseFeature (402 enterprise_required).
func TestCommunity_EveryManagementCallIsEnterpriseOnly(t *testing.T) {
	svc := newCommunityService()
	v := reflect.ValueOf(svc)
	ty := reflect.TypeOf((*Service)(nil)).Elem()
	require.Greater(t, ty.NumMethod(), 30)
	errType := reflect.TypeOf((*error)(nil)).Elem()
	for i := 0; i < ty.NumMethod(); i++ {
		m := ty.Method(i)
		if noProjectMethods[m.Name] {
			continue
		}
		t.Run(m.Name, func(t *testing.T) {
			fn := v.MethodByName(m.Name)
			args := make([]reflect.Value, fn.Type().NumIn())
			for j := range args {
				args[j] = reflect.Zero(fn.Type().In(j))
			}
			out := fn.Call(args)
			require.NotEmpty(t, out)
			last := out[len(out)-1]
			require.True(t, last.Type().Implements(errType), "%s returns an error last", m.Name)
			err, _ := last.Interface().(error)
			assert.ErrorIs(t, err, ErrEnterpriseFeature, m.Name)
			e, ok := AsError(err)
			require.True(t, ok)
			assert.Equal(t, http.StatusPaymentRequired, e.Status)
			assert.Equal(t, CodeEnterpriseRequired, e.Code)
		})
	}
}

func TestCommunity_RequestPathHasNoProjects(t *testing.T) {
	svc := NewService(Deps{})
	if IsEnterpriseAvailable() {
		t.Skip("enterprise implementation linked in")
	}
	assert.False(t, svc.Enabled())
	assert.False(t, svc.RequireProject())
	assert.False(t, svc.PersonalKeysEnabled())
	_, ok := svc.ProjectForApp(1)
	assert.False(t, ok)
	svc.ClearCache()
	ctx := context.Background()
	assert.NoError(t, svc.MatchEmailInvites(ctx, &models.User{}))
	assert.NoError(t, svc.UserDeactivated(ctx, 1))

	appKey := &models.Credential{}
	r, err := svc.ResolveRequest(ctx, appKey, &models.App{}, "")
	assert.NoError(t, err)
	assert.Nil(t, r, "an App key with no header is charged to no project")

	// The header is refused, never ignored.
	_, err = svc.ResolveRequest(ctx, appKey, &models.App{}, "APL-1")
	e, ok := AsError(err)
	require.True(t, ok)
	assert.Equal(t, http.StatusBadRequest, e.Status)

	_, err = svc.ResolveRequest(ctx, &models.Credential{Kind: models.CredentialKindPersonal}, nil, "")
	assert.ErrorIs(t, err, ErrEnterpriseFeature)
}

func TestError_IsAndAs(t *testing.T) {
	specific := ErrProjectMismatch.WithMessage("this key is bound to project APL-1, not APL-2")
	wrapped := fmt.Errorf("resolve: %w", specific)
	assert.ErrorIs(t, wrapped, ErrProjectMismatch)
	assert.NotErrorIs(t, wrapped, ErrProjectNotAllowed)
	e, ok := AsError(wrapped)
	require.True(t, ok)
	assert.Equal(t, CodeProjectMismatch, e.Code)
	assert.Equal(t, http.StatusForbidden, e.Status)
	assert.Equal(t, "this key is bound to project APL-1, not APL-2", e.Error())
	// The models layer's guard error maps to the 409 refusal.
	e, ok = AsError(fmt.Errorf("pin: %w", models.ErrManagedByProject))
	require.True(t, ok)
	assert.Equal(t, CodeManagedByProject, e.Code)
	assert.Equal(t, http.StatusConflict, e.Status)
	assert.ErrorIs(t, ErrManagedByProject, models.ErrManagedByProject)
	assert.NotErrorIs(t, ErrProjectMismatch, models.ErrManagedByProject)

	_, ok = AsError(errors.New("other"))
	assert.False(t, ok)

	for err, status := range map[*Error]int{
		ErrProjectRequired: 400, ErrProjectMismatch: 403, ErrProjectNotApplicable: 403,
		ErrProjectNotAllowed: 403, ErrProjectArchived: 403, ErrMembershipSuspended: 403,
		ErrManagedByProject: 409, ErrEnterpriseFeature: 402,
	} {
		assert.Equal(t, status, err.Status, string(err.Code))
	}
}
