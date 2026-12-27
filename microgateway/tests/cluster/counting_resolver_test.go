package cluster

import (
	"context"
	"sync/atomic"

	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// countingResolver counts what the control plane is asked.
type countingResolver struct {
	services.TokenClientResolver
	asked atomic.Int32
}

func (c *countingResolver) ProvisionTokenClient(ctx context.Context, req *pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
	c.asked.Add(1)
	return c.TokenClientResolver.ProvisionTokenClient(ctx, req)
}
