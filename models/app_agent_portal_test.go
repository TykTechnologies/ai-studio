package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An unknown scope is refused, never read as "both".
func TestPortalAgentApps_UnknownScope(t *testing.T) {
	db := setupTestDB(t)
	_, _, err := PortalAgentApps(db, 1, []uint{1}, PortalAgentFilter{Scope: "everyone"}, 0, 10)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "everyone")
}

// User 0 owns nothing: an App with user_id 0 is not listed as theirs.
func TestPortalAgentApps_UserZeroOwnsNothing(t *testing.T) {
	db := setupTestDB(t)
	app := &App{Name: "orphan agent", UserID: 0, Kind: AppKindAgent}
	require.NoError(t, app.Create(db))
	got, total, err := PortalAgentApps(db, 0, nil, PortalAgentFilter{}, 0, 10)
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.Zero(t, total)
}

// An agent whose key is off for no recorded reason awaits an administrator,
// with an approved client too: the gateways refuse its token as well.
func TestAgentsAwaitingApproval(t *testing.T) {
	db := setupTestDB(t)
	agent := func(name, reason string, active bool, bindings ...AppTokenBinding) App {
		a := App{Name: name, UserID: 1, Kind: AppKindAgent, AgentStatus: AgentStatusActive}
		require.NoError(t, a.Create(db))
		require.NoError(t, db.Model(&Credential{}).Where("id = ?", a.CredentialID).
			Updates(map[string]interface{}{"active": active, "suspended_reason": reason}).Error)
		for _, b := range bindings {
			b.AppID = a.ID
			require.NoError(t, db.Create(&b).Error)
		}
		return a
	}
	client := func(id, status string) AppTokenBinding {
		return AppTokenBinding{Kind: AppBindingTokenClient, IssuerID: 1, TenantID: "t1", ClientID: id, ApprovalStatus: status}
	}
	for _, tc := range []struct {
		app  App
		want bool
	}{
		{agent("key on", "", true), false},
		{agent("key never switched on", "", false), true},
		{agent("key off, client approved", "", false, client("c1", TokenBindingApproved)), true},
		{agent("key off, client pending", "", false, client("c2", TokenBindingPending)), true},
		{agent("key off, client rejected", "", false, client("c3", TokenBindingRejected)), true},
		{agent("key off, only its own binding", "", false, AppTokenBinding{Kind: AppBindingKey, ClientID: "k4", ApprovalStatus: TokenBindingApproved}), true},
		{agent("held for approval, client approved", CredentialSuspendedPendingApproval, false, client("c5", TokenBindingApproved)), true},
		{agent("being approved, client approved", CredentialSuspendedApproving, false, client("c6", TokenBindingApproved)), true},
		{agent("key on, client pending", "", true, client("c7", TokenBindingPending)), true},
		{agent("key on, SPIFFE ID pending", "", true, AppTokenBinding{Kind: AppBindingSPIFFE, ClientID: "spiffe://example.org/a", ApprovalStatus: TokenBindingPending}), true},
		// Nobody approves or rejects another kind of identity.
		{agent("key on, token subject pending", "", true, AppTokenBinding{Kind: AppBindingTokenSubject, IssuerID: 1, TenantID: "t1", ClientID: "s8", ApprovalStatus: TokenBindingPending}), false},
		{agent("suspended", CredentialSuspendedAgent, false), false},
	} {
		t.Run(tc.app.Name, func(t *testing.T) {
			got, err := AgentsAwaitingApproval(db, []App{tc.app})
			require.NoError(t, err)
			assert.Equal(t, tc.want, got[tc.app.ID])
		})
	}
}
