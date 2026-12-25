package models

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestMCPCredentialResponse_RevokeMode(t *testing.T) {
	for stored, shown := range map[string]string{
		"": "", MCPRevokeModeDeleted: MCPRevokeModeDeleted, MCPRevokeModeInactiveOnly: MCPRevokeModeInactiveOnly,
		"switched_off": MCPRevokeModeInactiveOnly,
	} {
		assert.Equal(t, shown, (&MCPCredential{RevokeMode: stored}).ToResponse().RevokeMode, stored)
	}
	assert.Empty(t, (&MCPCredential{Status: MCPCredentialSuspended, RevokeMode: "switched_off"}).ToResponse().RevokeMode)
}

func TestMCPCredentialTykConfirmed(t *testing.T) {
	yes, no, synced := true, false, time.Now()
	for name, tc := range map[string]struct {
		cred MCPCredential
		mode string
		want *bool
	}{
		"active":                                {MCPCredential{Status: MCPCredentialActive}, "", nil},
		"suspended, read as off":                {MCPCredential{Status: MCPCredentialSuspended, RevokeMode: MCPRevokeModeSwitchedOff}, "", &yes},
		"suspended, read as off, not resumed":   {MCPCredential{Status: MCPCredentialSuspended, RevokeMode: MCPRevokeModeSwitchedOff, LastError: "policy gone"}, "", &yes},
		"suspended by an older version":         {MCPCredential{Status: MCPCredentialSuspended}, "", &no},
		"suspended, may be on":                  {MCPCredential{Status: MCPCredentialSuspended, LastError: "403"}, "", &no},
		"revoked, deleted":                      {MCPCredential{Status: MCPCredentialRevoked, RevokeMode: MCPRevokeModeDeleted}, MCPRevokeModeDeleted, &yes},
		"revoked, deleted, may be back":         {MCPCredential{Status: MCPCredentialRevoked, RevokeMode: MCPRevokeModeDeleted, LastError: "403"}, MCPRevokeModeDeleted, &no},
		"revoked, gone, hash of another key":    {MCPCredential{Status: MCPCredentialRevoked, RevokeMode: MCPRevokeModeDeleted, LastError: mcpAnotherKey + "."}, MCPRevokeModeDeleted, &yes},
		"revoked, just switched off":            {MCPCredential{Status: MCPCredentialRevoked, RevokeMode: MCPRevokeModeInactiveOnly}, MCPRevokeModeInactiveOnly, &yes},
		"revoked, just switched off, may be on": {MCPCredential{Status: MCPCredentialRevoked, RevokeMode: MCPRevokeModeInactiveOnly, LastError: "403"}, MCPRevokeModeInactiveOnly, &no},
		"revoked by an older version":           {MCPCredential{Status: MCPCredentialRevoked, RevokeMode: MCPRevokeModeInactiveOnly, LastSyncedAt: &synced}, MCPRevokeModeInactiveOnly, &no},
		"revoked, read as off":                  {MCPCredential{Status: MCPCredentialRevoked, RevokeMode: MCPRevokeModeSwitchedOff, LastSyncedAt: &synced}, MCPRevokeModeInactiveOnly, &yes},
		"revoked, no mode":                      {MCPCredential{Status: MCPCredentialRevoked}, "", &no},
		"revoked, unknown mode":                 {MCPCredential{Status: MCPCredentialRevoked, RevokeMode: "requested"}, "requested", &no},
		"revoked, never had a key":              {MCPCredential{Status: MCPCredentialRevoked, TykKeyHash: "-"}, "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.cred.TykKeyHash == "-" {
				tc.cred.TykKeyHash = ""
			} else {
				tc.cred.TykKeyHash = "hash"
			}
			got := tc.cred.ToResponse()
			assert.Equal(t, tc.want, got.TykConfirmed)
			assert.Equal(t, tc.mode, got.RevokeMode)
		})
	}
}
