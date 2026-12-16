package grpc

import (
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// identityRequirementsPB is an LLM's or datasource's identity requirements
// for the config snapshot (TAS-123): nil when it requires nothing, so a
// resource without them hashes as before.
func identityRequirementsPB(r models.IdentityRequirements) *pb.IdentityRequirements {
	if r.IsZeroIdentityRequirements() {
		return nil
	}
	return &pb.IdentityRequirements{
		MinAssurance:       r.MinAssurance,
		RequireSubject:     r.RequireSubject,
		MaxDelegationDepth: int32(r.MaxDelegationDepth),
		RequiredAcr:        r.RequiredACR,
	}
}
