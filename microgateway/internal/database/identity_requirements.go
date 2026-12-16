package database

import pb "github.com/TykTechnologies/midsommar/v2/proto"

// IdentityRequirements are a hub LLM's or datasource's identity
// requirements (models.IdentityRequirements, TAS-123), embedded in LLM and
// Datasource; the zero value requires nothing.
type IdentityRequirements struct {
	MinAssurance       string `gorm:"size:16;not null;default:''" json:"min_assurance"`
	RequireSubject     string `gorm:"size:32;not null;default:''" json:"require_subject"`
	MaxDelegationDepth int    `gorm:"not null;default:0" json:"max_delegation_depth"`
	RequiredACR        string `gorm:"size:255;not null;default:''" json:"required_acr"`
}

// IdentityRequirementsFromPB reads the snapshot's requirements; nil is none.
func IdentityRequirementsFromPB(p *pb.IdentityRequirements) IdentityRequirements {
	if p == nil {
		return IdentityRequirements{}
	}
	return IdentityRequirements{
		MinAssurance:       p.MinAssurance,
		RequireSubject:     p.RequireSubject,
		MaxDelegationDepth: int(p.MaxDelegationDepth),
		RequiredACR:        p.RequiredAcr,
	}
}
