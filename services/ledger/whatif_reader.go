package ledger

import (
	"context"
	"errors"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ReadContent is the permission for levers that read captured content.
var ReadContent = authz.Read("trace-content")

// ToolInputsOf reads captured content from tracing. The user of a run needs
// ReadContent also when the run is calculated, and is who the audit records name.
func ToolInputsOf(db *gorm.DB, access rbac.Service, tracing func() agenttracing.Service) OpenToolInputs {
	return func(ctx context.Context, run *models.WhatIfResult) (ToolInputs, error) {
		reader, ok := tracing().(agenttracing.ToolInputReader)
		if !ok {
			return nil, ErrNoToolInputs
		}
		var user models.User
		switch err := db.WithContext(ctx).First(&user, run.CreatedBy).Error; {
		case errors.Is(err, gorm.ErrRecordNotFound) || err == nil && user.Disabled:
			return nil, agenttracing.ErrForbidden
		case err != nil:
			return nil, err
		}
		grants, err := access.ResolveGrants(ctx, &user)
		if err != nil {
			return nil, err
		}
		if !grants.Can(ReadContent) {
			return nil, agenttracing.ErrForbidden
		}
		viewer := agenttracing.Viewer{UserID: user.ID, AllApps: true, CanReadContent: true}
		who := agenttracing.AccessMeta{UserEmail: user.Email, UserName: user.Name, ActorType: user.AuditActorType()}
		return func(ctx context.Context, app uint, spans [][]byte, each func([]byte, agenttracing.ToolInput)) error {
			return reader.ToolInputs(ctx, viewer, app, spans, fmt.Sprintf("what-if run %d", run.ID), who, each)
		}, nil
	}
}
