package models

import (
	"testing"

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
