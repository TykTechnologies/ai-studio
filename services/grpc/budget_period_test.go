package grpc

import (
	"context"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto/ai_studio_management"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// TAS-46: the plugin management API returns budget_period on App and LLM
// reads and takes it on writes; an update without it keeps the stored one,
// and an unknown period is InvalidArgument.
func newBudgetPeriodServer(t *testing.T) (*AIStudioManagementServer, *models.User) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, models.InitModels(db))
	owner := &models.User{Email: "budget-period@example.com", Name: "Owner"}
	require.NoError(t, owner.Create(db))
	return NewAIStudioManagementServer(services.NewService(db)), owner
}

func assertInvalidArgument(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	st, ok := status.FromError(err)
	require.True(t, ok)
	assert.Equal(t, codes.InvalidArgument, st.Code())
	assert.Contains(t, st.Message(), "budget_period")
}

func TestManagementAPI_AppBudgetPeriod(t *testing.T) {
	ctx := context.Background()
	server, owner := newBudgetPeriodServer(t)

	created, err := server.CreateApp(ctx, &pb.CreateAppRequest{Name: "weekly", UserId: uint32(owner.ID), BudgetPeriod: "weekly"})
	require.NoError(t, err)
	assert.Equal(t, "weekly", created.App.BudgetPeriod)
	id := created.App.Id

	kept, err := server.UpdateApp(ctx, &pb.UpdateAppRequest{AppId: id, Name: "weekly", IsActive: true})
	require.NoError(t, err)
	assert.Equal(t, "weekly", kept.App.BudgetPeriod, "an update without budget_period keeps it")

	changed, err := server.UpdateApp(ctx, &pb.UpdateAppRequest{AppId: id, Name: "weekly", IsActive: true, BudgetPeriod: proto.String("daily")})
	require.NoError(t, err)
	assert.Equal(t, "daily", changed.App.BudgetPeriod)

	got, err := server.GetApp(ctx, &pb.GetAppRequest{AppId: id})
	require.NoError(t, err)
	assert.Equal(t, "daily", got.App.BudgetPeriod)

	_, err = server.CreateApp(ctx, &pb.CreateAppRequest{Name: "bad", UserId: uint32(owner.ID), BudgetPeriod: "fortnightly"})
	assertInvalidArgument(t, err)
	_, err = server.UpdateApp(ctx, &pb.UpdateAppRequest{AppId: id, Name: "weekly", BudgetPeriod: proto.String("Weekly")})
	assertInvalidArgument(t, err)
}

func TestManagementAPI_LLMBudgetPeriod(t *testing.T) {
	ctx := context.Background()
	server, _ := newBudgetPeriodServer(t)

	created, err := server.CreateLLM(ctx, &pb.CreateLLMRequest{Name: "weekly", Vendor: string(models.OPENAI), DefaultModel: "gpt-4o",
		ApiEndpoint: "https://api.openai.com/v1", Active: true, BudgetPeriod: "weekly"})
	require.NoError(t, err)
	assert.Equal(t, "weekly", created.Llm.BudgetPeriod)
	id := created.Llm.Id

	update := func(period *string) *pb.UpdateLLMRequest {
		return &pb.UpdateLLMRequest{LlmId: id, Name: "weekly", DefaultModel: "gpt-4o", ApiEndpoint: "https://api.openai.com/v1",
			ApiKey: "[redacted]", Active: true, BudgetPeriod: period}
	}
	kept, err := server.UpdateLLM(ctx, update(nil))
	require.NoError(t, err)
	assert.Equal(t, "weekly", kept.Llm.BudgetPeriod, "an update without budget_period keeps it")

	changed, err := server.UpdateLLM(ctx, update(proto.String("daily")))
	require.NoError(t, err)
	assert.Equal(t, "daily", changed.Llm.BudgetPeriod)

	got, err := server.GetLLM(ctx, &pb.GetLLMRequest{LlmId: id})
	require.NoError(t, err)
	assert.Equal(t, "daily", got.Llm.BudgetPeriod)

	_, err = server.CreateLLM(ctx, &pb.CreateLLMRequest{Name: "bad", Vendor: string(models.OPENAI), DefaultModel: "gpt-4o",
		ApiEndpoint: "https://api.openai.com/v1", BudgetPeriod: "fortnightly"})
	assertInvalidArgument(t, err)
	_, err = server.UpdateLLM(ctx, update(proto.String("Weekly")))
	assertInvalidArgument(t, err)
}
