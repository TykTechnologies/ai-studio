package services

import (
	"strings"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog/log"
	"google.golang.org/protobuf/proto"
)

// Token authentication on the edge (TAS-51). The
// token issuers and settings of the snapshot are held in memory, installed
// after each apply (an edge restarted without a control plane applies its
// stored snapshot again, which installs them again); their request header
// values stay encrypted until InstalledTokenAuth decrypts them, in memory
// only. Each endpoint's token auth is stored (database.EndpointTokenAuth).

// installedTokenAuth is the issuers and settings of the snapshot last
// applied.
var installedTokenAuth atomic.Pointer[tokenAuthSnapshot]

type tokenAuthSnapshot struct {
	issuers  []*pb.TokenIssuerConfig
	settings *pb.TokenAuthSettingsConfig
	// domains are the SPIFFE trust domains (contract R10, TAS-84 znqr.49).
	domains []*pb.SPIFFETrustDomainConfig
}

// installTokenAuth holds a snapshot's issuers, settings and SPIFFE trust
// domains (copies).
func installTokenAuth(issuers []*pb.TokenIssuerConfig, settings *pb.TokenAuthSettingsConfig, domains ...*pb.SPIFFETrustDomainConfig) {
	snap := &tokenAuthSnapshot{issuers: make([]*pb.TokenIssuerConfig, 0, len(issuers))}
	for _, is := range issuers {
		if is != nil {
			snap.issuers = append(snap.issuers, proto.Clone(is).(*pb.TokenIssuerConfig))
		}
	}
	for _, d := range domains {
		if d != nil {
			snap.domains = append(snap.domains, proto.Clone(d).(*pb.SPIFFETrustDomainConfig))
		}
	}
	if settings != nil {
		snap.settings = proto.Clone(settings).(*pb.TokenAuthSettingsConfig)
	}
	installedTokenAuth.Store(snap)
}

// InstalledTokenAuth returns the token auth configuration of the snapshot
// last applied, header values decrypted with decrypt. An issuer whose URL,
// JWKS URI or a header value the control plane could not resolve (a bare
// "$ENV/" or secrets.RefusedCredential), or whose header value does not
// decrypt here, is marked Unusable, and logged: its tokens are refused
// with issuer_unusable. Settings not sent are the defaults.
func InstalledTokenAuth(decrypt func(string) (string, error)) tokenauth.Config {
	snap := installedTokenAuth.Load()
	if snap == nil {
		return tokenauth.Config{}
	}
	cfg := tokenauth.Config{Issuers: make([]tokenauth.Issuer, 0, len(snap.issuers))}
	for _, is := range snap.issuers {
		cfg.Issuers = append(cfg.Issuers, tokenIssuerFromSnapshot(is, decrypt))
	}
	for _, d := range snap.domains {
		cfg.TrustDomains = append(cfg.TrustDomains, tokenauth.TrustDomain{
			ID: uint(d.Id), Name: d.Name, TrustDomain: d.TrustDomain, Audiences: d.Audiences,
			BundleSource: d.BundleSource, StaticBundle: d.StaticBundle,
			BundleEndpointURL: d.BundleEndpointUrl, CABundle: d.CaBundle, Enabled: true,
		})
	}
	if s := snap.settings; s != nil {
		leeway := time.Duration(s.TokenLeewaySeconds) * time.Second
		cfg.Settings = tokenauth.Settings{
			JWKSCacheTTL: time.Duration(s.JwksCacheTtlSeconds) * time.Second,
			JWKSMaxStale: time.Duration(s.JwksMaxStaleSeconds) * time.Second,
			Leeway:       &leeway,
		}
	}
	return cfg
}

func tokenIssuerFromSnapshot(is *pb.TokenIssuerConfig, decrypt func(string) (string, error)) tokenauth.Issuer {
	out := tokenauth.Issuer{
		ID: uint(is.Id), Slug: is.Slug, Name: is.Name,
		IssuerURL: is.IssuerUrl, JWKSURI: is.JwksUri, Audience: is.Audience,
		TenantClaim: is.TenantClaim, ClientIDClaim: is.ClientIdClaim,
		SubjectClaim: is.SubjectClaim, PermissionsClaim: is.PermissionsClaim,
		Adapter: is.Adapter, SubjectMode: is.SubjectMode,
		AdditionalClaims: is.AdditionalClaims, CABundle: is.CaBundle, Enabled: is.Enabled,
	}
	unusable := func(what string) {
		out.Unusable = true
		log.Error().Str("issuer", is.Slug).Str("field", what).
			Msg("Token issuer is unusable: the control plane could not resolve a value, or it does not decrypt; its tokens are refused (issuer_unusable)")
	}
	for what, v := range map[string]string{"issuer_url": is.IssuerUrl, "jwks_uri": is.JwksUri} {
		if secrets.IsReference(v) {
			unusable(what)
		}
	}
	if len(is.RequestHeadersEncrypted) > 0 {
		out.RequestHeaders = make(map[string]string, len(is.RequestHeadersEncrypted))
		for name, enc := range is.RequestHeadersEncrypted {
			v, err := decrypt(enc)
			if err != nil || v == secrets.RefusedCredential || secrets.IsReference(v) || strings.HasPrefix(v, "$ENC/") {
				unusable("request header " + name)
				continue
			}
			out.RequestHeaders[name] = v
		}
	}
	return out
}

// syncEndpointTokenAuth stores the token auth the snapshot carries on
// LLMs, tools, datasources, routers and custom-endpoint plugins.
func (s *EdgeSyncService) syncEndpointTokenAuth(tx *gorm.DB, config *pb.ConfigurationSnapshot) error {
	var rows []database.EndpointTokenAuth
	add := func(objectType string, objectID uint32, ta *pb.EndpointTokenAuthConfig) {
		if ta == nil || !ta.Enabled {
			return
		}
		ids := make([]uint, len(ta.IssuerIds))
		for i, id := range ta.IssuerIds {
			ids[i] = uint(id)
		}
		rows = append(rows, database.EndpointTokenAuth{ObjectType: objectType, ObjectID: uint(objectID), IssuerIDs: ids, AllowAppKeys: ta.AllowAppKeys})
	}
	for _, l := range config.Llms {
		add(database.EndpointTypeLLM, l.Id, l.TokenAuth)
	}
	for _, ds := range config.Datasources {
		add(database.EndpointTypeDatasource, ds.Id, ds.TokenAuth)
	}
	for _, tool := range config.Tools {
		add(database.EndpointTypeTool, tool.Id, tool.TokenAuth)
	}
	for _, router := range config.ModelRouters {
		add(database.EndpointTypeModelRouter, router.Id, router.TokenAuth)
	}
	for _, router := range config.SemanticRouters {
		add(database.EndpointTypeSemanticRouter, router.Id, router.TokenAuth)
	}
	seenPlugin := make(map[uint32]bool, len(config.Plugins))
	for _, plugin := range config.Plugins {
		if seenPlugin[plugin.Id] {
			continue
		}
		seenPlugin[plugin.Id] = true
		add(database.EndpointTypePlugin, plugin.Id, plugin.TokenAuth)
	}
	if len(rows) == 0 {
		return nil
	}
	return tx.CreateInBatches(rows, 100).Error
}

// clearEndpointTokenAuth deletes the token auth of the endpoints of this
// edge's namespace (and global ones) before they are stored again.
func (s *EdgeSyncService) clearEndpointTokenAuth(tx *gorm.DB) error {
	for objectType, table := range map[string]string{
		database.EndpointTypeLLM:            "llms",
		database.EndpointTypeDatasource:     "datasources",
		database.EndpointTypeTool:           "tools",
		database.EndpointTypeModelRouter:    "model_routers",
		database.EndpointTypeSemanticRouter: "semantic_routers",
		database.EndpointTypePlugin:         "plugins",
	} {
		if err := tx.Exec("DELETE FROM endpoint_token_auths WHERE object_type = ? AND object_id IN (SELECT id FROM "+table+" WHERE namespace = ? OR namespace = '')", objectType, s.namespace).Error; err != nil {
			return err
		}
	}
	return nil
}
