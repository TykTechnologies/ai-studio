package services

import (
	"context"
	"errors"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/stretchr/testify/assert"
)

type listedKeys struct {
	tykmcp.Service
	keys []models.MCPCredentialResponse
	err  error
}

func (l listedKeys) ListCredentials(_ context.Context, f tykmcp.CredentialFilter) (*tykmcp.CredentialList, error) {
	if l.err != nil {
		return nil, l.err
	}
	if f.AppID != 7 {
		return &tykmcp.CredentialList{}, nil
	}
	from := min((f.Page-1)*f.PageSize, len(l.keys))
	return &tykmcp.CredentialList{Credentials: l.keys[from:min(from+f.PageSize, len(l.keys))], Total: int64(len(l.keys))}, nil
}

func TestMCPKeyWarnings(t *testing.T) {
	key := func(status, lastError string) models.MCPCredentialResponse {
		mode := ""
		if status == models.MCPCredentialSuspended && lastError == "" {
			mode = models.MCPRevokeModeSwitchedOff
		} else if status == models.MCPCredentialRevoked {
			mode = models.MCPRevokeModeDeleted
		}
		c := models.MCPCredential{RevokeMode: mode, Status: status, LastError: lastError, TykKeyHash: "0123456789", Connection: &models.TykConnection{Name: "Prod"}}
		return c.ToResponse()
	}
	for name, tc := range map[string]struct {
		key  models.MCPCredentialResponse
		want string
	}{
		"suspended":                  {key(models.MCPCredentialSuspended, ""), ""},
		"suspended, not confirmed":   {key(models.MCPCredentialSuspended, "no API"), "on Prod may still be on. AI Studio tries again with every sync: no API"},
		"suspended, never looked at": {models.MCPCredentialResponse{Status: models.MCPCredentialSuspended, TykConfirmed: new(bool), TykKeyHash: "0123456789", ConnectionName: "Prod"}, "every sync."},
		"revoked":                    {key(models.MCPCredentialRevoked, ""), ""},
		"revoked, not confirmed":     {key(models.MCPCredentialRevoked, "no answer"), "every sync: no answer"},
		"active":                     {key(models.MCPCredentialActive, "403"), "every sync: 403"},
		"active, no error yet":       {key(models.MCPCredentialActive, ""), "every sync."},
		"minting":                    {key(models.MCPCredentialMinting, ""), ""},
	} {
		t.Run(name, func(t *testing.T) {
			svc := &Service{TykMCP: listedKeys{keys: []models.MCPCredentialResponse{tc.key}}}
			got := svc.MCPKeyWarnings(context.Background(), 7, true)
			if tc.want == "" {
				assert.Empty(t, got)
				return
			}
			if assert.Len(t, got, 1) {
				assert.Contains(t, got[0], tc.want)
			}
			// Without the cause, which names the Dashboard and its settings.
			got = svc.MCPKeyWarnings(context.Background(), 7, false)
			if assert.Len(t, got, 1) {
				assert.Equal(t, "The App's Tyk key 01234567 on Prod may still be on. AI Studio tries again with every sync.", got[0])
			}
		})
	}
	many := make([]models.MCPCredentialResponse, tykmcp.MaxPageSize, tykmcp.MaxPageSize+1)
	for i := range many {
		many[i] = key(models.MCPCredentialRevoked, "")
	}
	many = append(many, key(models.MCPCredentialRevoked, "no answer"))
	assert.Len(t, (&Service{TykMCP: listedKeys{keys: many}}).MCPKeyWarnings(context.Background(), 7, true), 1, "a key on the second page")
	assert.Empty(t, (&Service{}).MCPKeyWarnings(context.Background(), 7, true))
	assert.Empty(t, (&Service{TykMCP: listedKeys{err: tykmcp.ErrEnterpriseFeature}}).MCPKeyWarnings(context.Background(), 7, true))
	unread := &Service{TykMCP: listedKeys{err: errors.New("db down")}}
	const notChecked = "AI Studio could not check whether the App's Tyk keys are switched off."
	assert.Equal(t, []string{notChecked + " Look at them under MCP credentials."}, unread.MCPKeyWarnings(context.Background(), 7, true))
	assert.Equal(t, []string{notChecked + " Ask an administrator to look at them."}, unread.MCPKeyWarnings(context.Background(), 7, false), "the portal has no such page")
}
