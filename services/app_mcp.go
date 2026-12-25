package services

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
)

// ErrMCPServerNotVisible is returned when an App would be bound to an MCP
// server the caller's teams cannot see, or one that is not published and
// active on its Dashboard.
var ErrMCPServerNotVisible = errors.New("MCP server is not available to this app")

// ErrMCPServerNotBrokerable is returned when an App would be bound to an MCP
// server AI Studio issues no key for (OAuth, mTLS, keyless, or no policy
// bundle pinned yet): the App would grant nothing, so it is refused.
var ErrMCPServerNotBrokerable = errors.New("AI Studio cannot issue a key for this MCP server; connect to it directly")

// ValidateMCPServerBindings checks that every server may be bound by this
// user to an App with the given providers: visible (team grant, or any
// published server for an administrator), published and active on the
// Dashboard, and within the privacy rule (no server above the App's
// highest-privacy provider). It returns the servers in the order given.
func (s *Service) ValidateMCPServerBindings(userID uint, isAdmin bool, llmIDs []uint, serverIDs []uint) ([]models.MCPServer, error) {
	ids := uniqueUintIDs(serverIDs)
	if len(ids) == 0 {
		return nil, nil
	}
	var q = s.DB.Model(&models.MCPServer{})
	if isAdmin {
		q = q.Where("mcp_servers.is_active = ? AND mcp_servers.dashboard_state = ?", true, models.MCPDashboardActive)
	} else {
		q = models.AccessibleMCPServerQuery(s.DB, userID)
	}
	var servers []models.MCPServer
	if err := q.Where("mcp_servers.id IN ?", ids).Group("mcp_servers.id").Find(&servers).Error; err != nil {
		return nil, err
	}
	byID := map[uint]models.MCPServer{}
	for _, srv := range servers {
		byID[srv.ID] = srv
	}
	ordered := make([]models.MCPServer, 0, len(ids))
	for _, id := range ids {
		srv, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("%w: server %d", ErrMCPServerNotVisible, id)
		}
		if !srv.Brokerable {
			return nil, fmt.Errorf("%w: %s", ErrMCPServerNotBrokerable, srv.Name)
		}
		ordered = append(ordered, srv)
	}

	// Like tools, MCP servers are only compared once the App has a provider:
	// an App that exists to hold a credential for an external MCP client has
	// nothing to leak to.
	if len(llmIDs) == 0 {
		return ordered, nil
	}
	llms, err := s.loadLLMPrivacyScores(llmIDs)
	if err != nil {
		return nil, err
	}
	maxLLMScore, maxLLMName := -1, ""
	for _, llmID := range llmIDs {
		if llm := llms[llmID]; llm.Score > maxLLMScore {
			maxLLMScore, maxLLMName = llm.Score, llm.Name
		}
	}
	for _, srv := range ordered {
		if srv.PrivacyScore == nil {
			continue
		}
		if *srv.PrivacyScore > maxLLMScore {
			return nil, &PrivacyScoreMismatch{
				ResourceKind: "MCP server", ResourceName: srv.Name, ResourceScore: *srv.PrivacyScore,
				LLMName: maxLLMName, MaxLLMScore: maxLLMScore,
			}
		}
	}
	return ordered, nil
}

// SetAppMCPServers replaces the App's MCP server bindings, reconciles the
// access-grant ledger and returns the App reloaded with its associations,
// so callers answer with the new state without a second fetch. Callers
// validate with ValidateMCPServerBindings first.
// Unless opts name a full administrator (WithCapabilityActor), a change
// clears the App's attested guardrail capability; the returned App's
// GuardrailCapabilityReset says so.
func (s *Service) SetAppMCPServers(appID uint, serverIDs []uint, opts ...AppOption) (*models.App, error) {
	return s.SetAppMCPServersIn(context.Background(), appID, serverIDs, opts...)
}

// SetAppMCPServersIn is SetAppMCPServers as one part of a request: the wait
// for Tyk is left to the SyncMCPGrantsOnce that ctx comes from.
func (s *Service) SetAppMCPServersIn(ctx context.Context, appID uint, serverIDs []uint, opts ...AppOption) (*models.App, error) {
	var app models.App
	if err := s.DB.First(&app, appID).Error; err != nil {
		return nil, err
	}
	ids := uniqueUintIDs(serverIDs)
	o := resolveAppOptions(opts)
	if err := s.refuseMemberAppSetChange(appID, o, func() ([]string, error) {
		var bound []uint
		err := s.DB.Table("app_mcp_servers").Where("app_id = ?", appID).Pluck("mcp_server_id", &bound).Error
		return uintStrings(bound), err
	}, uintStrings(ids)); err != nil {
		return nil, err
	}
	var servers []models.MCPServer
	if len(ids) > 0 {
		if err := s.DB.Where("id IN ?", ids).Find(&servers).Error; err != nil {
			return nil, err
		}
	}
	reset, err := s.guardCapabilityDrift(appID, o, func() error {
		return s.DB.Model(&app).Association("MCPServers").Replace(servers)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to set app MCP servers: %w", err)
	}
	s.syncAppMCPGrantsIn(ctx, appID)
	out, err := s.GetAppByID(appID)
	if err != nil {
		return nil, err
	}
	out.GuardrailCapabilityReset = reset
	return out, nil
}

// ClearAppMCPServers removes every MCP binding (App deletion).
func (s *Service) ClearAppMCPServers(appID uint) error {
	app := models.App{}
	app.ID = appID
	if err := s.DB.Model(&app).Association("MCPServers").Clear(); err != nil {
		return err
	}
	return nil
}

// GetAppMCPServers lists the MCP servers bound to an App.
func (s *Service) GetAppMCPServers(appID uint) ([]models.MCPServer, error) {
	var app models.App
	if err := s.DB.Preload("MCPServers").Preload("MCPServers.Connection").First(&app, appID).Error; err != nil {
		return nil, err
	}
	return app.MCPServers, nil
}

// mcpGrantSyncTimeout bounds what one change waits for Tyk, however many
// Apps and keys it touches. A variable for tests.
var mcpGrantSyncTimeout = 30 * time.Second

// syncAppMCPGrants asks the Tyk MCP integration (Enterprise) to bring the
// grants and Tyk keys of Apps in step with them. Best effort: a failure is
// logged, never surfaced to the operation that triggered it, and the
// integration's next scheduled sync tries again.
//
// Tyk may be slow or not answer, so callers defer it: ending the App's OAuth
// tokens and telling the edges never wait for it.
func (s *Service) syncAppMCPGrants(appIDs ...uint) {
	if s.TykMCP == nil || len(appIDs) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), mcpGrantSyncTimeout)
	defer cancel()
	// Every App is visited, also once the time is up: its grants are closed
	// in Studio's own database, and its keys record why they are not off.
	for _, appID := range appIDs {
		if err := s.TykMCP.SyncAppGrants(ctx, appID); err != nil {
			logAppMCPGrantSyncFailure(appID, err)
		}
	}
}

// mcpGrantBatch collects the Apps of one SyncMCPGrantsOnce.
type mcpGrantBatch struct {
	mu     sync.Mutex
	appIDs []uint
	closed bool
}

type mcpGrantBatchKey struct{}

func (b *mcpGrantBatch) add(appIDs []uint) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		b.appIDs = append(b.appIDs, appIDs...)
	}
	return !b.closed
}

func (b *mcpGrantBatch) close() []uint {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return uniqueUintIDs(b.appIDs)
}

// SyncMCPGrantsOnce runs a change of several Apps and asks Tyk once, for all
// of them, when it is over: every App is off in AI Studio before the first
// wait, and they share one limit. It does so also if the change fails part
// way. Inside another SyncMCPGrantsOnce that one asks. What still uses the
// context afterwards asks for itself.
func (s *Service) SyncMCPGrantsOnce(ctx context.Context, change func(context.Context) error) error {
	b := &mcpGrantBatch{}
	defer func() { s.syncAppMCPGrantsIn(ctx, b.close()...) }()
	return change(context.WithValue(ctx, mcpGrantBatchKey{}, b))
}

// syncAppMCPGrantsIn is syncAppMCPGrants, left to the SyncMCPGrantsOnce that
// ctx comes from, if any.
func (s *Service) syncAppMCPGrantsIn(ctx context.Context, appIDs ...uint) {
	if b, ok := ctx.Value(mcpGrantBatchKey{}).(*mcpGrantBatch); ok && b.add(appIDs) {
		return
	}
	s.syncAppMCPGrants(appIDs...)
}

// syncMCPGrantsOfCredential is syncAppMCPGrants for the App a credential
// belongs to.
func (s *Service) syncMCPGrantsOfCredential(credentialID uint) {
	if s.TykMCP == nil || credentialID == 0 {
		return
	}
	var appIDs []uint
	if err := s.DB.Model(&models.App{}).Where("credential_id = ?", credentialID).Pluck("id", &appIDs).Error; err != nil {
		logger.Warnf("mcp access grants of credential %d not reconciled: %v", credentialID, err)
		return
	}
	s.syncAppMCPGrants(appIDs...)
}

// MCPKeyWarnings says which Tyk keys of an App that was just suspended or
// revoked Tyk has not confirmed to be off, for the person who did it. With
// cause, each says why (administrators). A key list that cannot be read is
// a warning too.
func (s *Service) MCPKeyWarnings(ctx context.Context, appID uint, cause bool) []string {
	if s.TykMCP == nil {
		return nil
	}
	var keys []models.MCPCredentialResponse
	for page := 1; ; page++ {
		list, err := s.TykMCP.ListCredentials(ctx, tykmcp.CredentialFilter{AppID: appID, Page: page, PageSize: tykmcp.MaxPageSize})
		if errors.Is(err, tykmcp.ErrEnterpriseFeature) {
			return nil
		}
		if err != nil {
			logger.Warnf("mcp keys of app %d not checked after it was switched off: %v", appID, err)
			msg := "AI Studio could not check whether the App's Tyk keys are switched off."
			if cause {
				msg += " Look at them under MCP credentials."
			} else {
				msg += " Ask an administrator to look at them."
			}
			return []string{msg}
		}
		keys = append(keys, list.Credentials...)
		if len(list.Credentials) == 0 || int64(len(keys)) >= list.Total {
			break
		}
	}
	var out []string
	for _, c := range keys {
		switch c.Status {
		case models.MCPCredentialSuspended, models.MCPCredentialRevoked:
			if c.TykConfirmed == nil || *c.TykConfirmed {
				continue
			}
		case models.MCPCredentialMinting, models.MCPCredentialFailed:
			continue // no key yet: the mint withdraws it once it sees the App
		}
		key := "key"
		if c.KeyHint != "" {
			key = "key …" + c.KeyHint
		} else if len(c.TykKeyHash) >= 8 {
			key = "key " + c.TykKeyHash[:8]
		}
		msg := fmt.Sprintf("The App's Tyk %s on %s may still be on. AI Studio tries again with every sync", key, c.ConnectionName)
		if cause && c.LastError != "" {
			msg += ": " + c.LastError
		} else {
			msg += "."
		}
		out = append(out, msg)
	}
	return out
}

func logAppMCPGrantSyncFailure(appID uint, err error) {
	logger.Warnf("mcp access grants for app %d not reconciled: %v", appID, err)
}

func uniqueUintIDs(in []uint) []uint {
	seen := map[uint]bool{}
	out := make([]uint, 0, len(in))
	for _, v := range in {
		if v == 0 || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}
