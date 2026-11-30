package grpc

import (
	"context"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/studiodb"
	pb "github.com/TykTechnologies/midsommar/v2/proto/ai_studio_management"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// The management API sets, returns and changes the 1 hour cache write
// price; an update that leaves it unset keeps it (TAS-47).
func TestModelPricing_CacheWrite1hPT(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, studiodb.Migrate(db))
	server := NewModelPricingServer(services.NewService(db))
	ctx := context.Background()

	created, err := server.CreateModelPrice(ctx, &pb.CreateModelPriceRequest{ModelName: "claude-sonnet-5", Vendor: "anthropic",
		Cpt: 0.000015, Cpit: 0.000003, CacheWritePt: 0.00000375, CacheWrite_1HPt: 0.000006, Currency: "USD"})
	require.NoError(t, err)
	assert.Equal(t, 0.000006, created.GetModelPrice().GetCacheWrite_1HPt())
	id := created.GetModelPrice().GetId()

	got, err := server.GetModelPrice(ctx, &pb.GetModelPriceRequest{ModelPriceId: id})
	require.NoError(t, err)
	assert.Equal(t, 0.000006, got.GetModelPrice().GetCacheWrite_1HPt())

	update := func(v *float64) *pb.ModelPriceInfo {
		t.Helper()
		resp, err := server.UpdateModelPrice(ctx, &pb.UpdateModelPriceRequest{ModelPriceId: id, ModelName: "claude-sonnet-5", Vendor: "anthropic",
			Cpt: 0.000015, Cpit: 0.000003, CacheWritePt: 0.00000375, Currency: "USD", CacheWrite_1HPt: v})
		require.NoError(t, err)
		return resp.GetModelPrice()
	}
	assert.Equal(t, 0.000006, update(nil).GetCacheWrite_1HPt(), "unset keeps the stored price")
	assert.Equal(t, 0.000007, update(proto.Float64(0.000007)).GetCacheWrite_1HPt())
	assert.Zero(t, update(proto.Float64(0)).GetCacheWrite_1HPt(), "0 clears it")

	list, err := server.ListModelPrices(ctx, &pb.ListModelPricesRequest{Page: 1, Limit: 10})
	require.NoError(t, err)
	require.Len(t, list.GetModelPrices(), 1)
}
