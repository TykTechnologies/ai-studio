package grpc

import (
	"errors"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Token authentication on edge gateways (TAS-51).
//
// The enabled token issuers, the settings (when saved) and each endpoint's
// token auth travel in the snapshot and count in the checksum, so a change
// marks edges pending. Request header values are encrypted with
// encryptForMicrogateway, whose ciphertexts the checksum replaces with
// digests. Which client maps to which App (the binding table) travels on the
// stream instead (token_bindings.go), outside the checksum.

// snapshotTokenIssuers returns the enabled issuers for edges. URLs are
// resolved with secrets.ForEdge (one that does not resolve goes as a bare
// "$ENV/"); header values like an LLM key (secrets.CredentialRefForEdge:
// one that does not resolve goes as secrets.RefusedCredential) and
// encrypted. The edge refuses the tokens of an issuer with an unresolved
// value (issuer_unusable). An issuer whose headers cannot be encrypted goes
// without them and with a bare "$ENV/" issuer URL, and is logged: the edge
// marks it unusable, so its tokens are refused as issuer_unusable. URLs
// and headers resolve as the hub's Test connection does (secrets.ResolveRef,
// no workspace).
func (s *ControlServer) snapshotTokenIssuers() ([]*pb.TokenIssuerConfig, error) {
	var issuers []models.TokenIssuer
	if err := s.db.Where("enabled = ?", true).Order("id").Find(&issuers).Error; err != nil {
		return nil, err
	}
	out := make([]*pb.TokenIssuerConfig, 0, len(issuers))
	for _, i := range issuers {
		issuerURL := secrets.ForEdge(secrets.ResolveRef(i.IssuerURL))
		headers, err := s.tokenIssuerHeadersForEdge(i.RequestHeaders)
		if err != nil {
			logger.Log.Error().Err(err).Str("issuer", i.Slug).Msg("Failed to encrypt token issuer request headers - the issuer is sent unusable; its tokens are refused (issuer_unusable)")
			headers, issuerURL = nil, secrets.EnvRefPrefix
		}
		out = append(out, &pb.TokenIssuerConfig{
			Id:                      uint32(i.ID),
			Slug:                    i.Slug,
			Name:                    i.Name,
			IssuerUrl:               issuerURL,
			JwksUri:                 secrets.ForEdge(secrets.ResolveRef(i.JWKSURI)),
			Audience:                i.Audience,
			TenantClaim:             i.TenantClaim,
			ClientIdClaim:           i.ClientIDClaim,
			SubjectClaim:            i.SubjectClaim,
			Adapter:                 i.Adapter,
			SubjectMode:             i.SubjectMode,
			PermissionsClaim:        i.PermissionsClaim,
			AdditionalClaims:        i.AdditionalClaims,
			RequestHeadersEncrypted: headers,
			CaBundle:                i.CABundle,
			Enabled:                 true,
		})
		// Just-in-time provisioning (TAS-84 znqr.27): the edge asks the hub
		// to provision users for this issuer's verified subjects. Set only
		// while it is on, so an issuer without it keeps its checksum.
		if i.JITProvisioning {
			out[len(out)-1].JitProvisioning = true
		}
		// The issuer's tokens decide their users' groups (znqr.312); set
		// only when they do, for the same reason.
		if i.ManagesGroups() {
			is := out[len(out)-1]
			is.GroupsClaim = i.GroupsClaim
			for value, id := range i.GroupMapping {
				if is.GroupMapping == nil {
					is.GroupMapping = make(map[string]uint32, len(i.GroupMapping))
				}
				is.GroupMapping[value] = uint32(id)
			}
			if i.DefaultGroupID != nil {
				is.DefaultGroupId = uint32(*i.DefaultGroupID)
			}
		}
	}
	return out, nil
}

func (s *ControlServer) tokenIssuerHeadersForEdge(headers map[string]string) (map[string]string, error) {
	if len(headers) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(headers))
	for name, v := range headers {
		enc, err := s.encryptForMicrogateway(secrets.CredentialRefForEdge(v))
		if err != nil {
			return nil, fmt.Errorf("header %q: %w", name, err)
		}
		out[name] = enc
	}
	return out, nil
}

// snapshotTokenAuthSettings returns the saved settings, or nil when none
// are saved (edges use the defaults), so a hub that never used token auth
// keeps the checksum it had.
func snapshotTokenAuthSettings(db *gorm.DB) (*pb.TokenAuthSettingsConfig, error) {
	var row models.TokenAuthSettings
	err := db.Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &pb.TokenAuthSettingsConfig{
		JwksCacheTtlSeconds:     int32(row.JWKSCacheTTLSeconds),
		JwksMaxStaleSeconds:     int32(row.JWKSMaxStaleSeconds),
		TokenLeewaySeconds:      int32(row.TokenLeewaySeconds),
		AutoProvisionEnabled:    row.AutoProvisionEnabled,
		RequireApproval:         row.RequireApproval,
		ProvisionTimeoutSeconds: int32(row.ProvisionTimeoutSeconds),
	}, nil
}

// snapshotEndpointTokenAuth returns the token auth of every endpoint that
// has it on, by endpoint. An endpoint with it off (no row, or a row turned
// off) has none, so it keeps the snapshot it had.
func snapshotEndpointTokenAuth(db *gorm.DB) (map[endpointKey]*pb.EndpointTokenAuthConfig, error) {
	rows, err := models.ListEndpointTokenAuth(db)
	if err != nil {
		return nil, err
	}
	out := make(map[endpointKey]*pb.EndpointTokenAuthConfig, len(rows))
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		ids := make([]uint32, len(r.IssuerIDs))
		for i, id := range r.IssuerIDs {
			ids[i] = uint32(id)
		}
		out[endpointKey{r.ObjectType, r.ObjectID}] = &pb.EndpointTokenAuthConfig{
			Enabled:      true,
			IssuerIds:    ids,
			AllowAppKeys: r.AllowAppKeys,
		}
	}
	return out, nil
}

// snapshotSPIFFETrustDomains returns the enabled SPIFFE trust domains for
// edges (contract R10, TAS-84 znqr.49). They hold no secret: a bundle is
// public keys, a bundle endpoint a public URL.
func snapshotSPIFFETrustDomains(db *gorm.DB) ([]*pb.SPIFFETrustDomainConfig, error) {
	var domains []models.SPIFFETrustDomain
	if err := db.Where("enabled = ?", true).Order("id").Find(&domains).Error; err != nil {
		return nil, err
	}
	out := make([]*pb.SPIFFETrustDomainConfig, 0, len(domains))
	for _, d := range domains {
		out = append(out, &pb.SPIFFETrustDomainConfig{
			Id:                uint32(d.ID),
			Name:              d.Name,
			TrustDomain:       d.TrustDomain,
			Audiences:         d.Audiences,
			BundleSource:      d.BundleSource,
			StaticBundle:      d.StaticBundle,
			BundleEndpointUrl: d.BundleEndpointURL,
			CaBundle:          d.CABundle,
		})
	}
	return out, nil
}
