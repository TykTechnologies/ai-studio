package models

import (
	"encoding/json"
	"strings"
	"time"
)

// MCPAggregator is the Tyk MCP aggregator proxy (x-tyk-mcp-aggregator, Tyk
// 5.17) Studio keeps for one App on one Tyk connection: a single MCP
// endpoint for the App's MCP servers there. Opt-in per App and connection;
// the members are fixed when the aggregator is saved. The App's minted Tyk
// key on the connection is granted the aggregator's API (on a Dashboard
// through TykPolicyID, a Studio-managed access policy).
type MCPAggregator struct {
	ID           uint      `gorm:"primaryKey" json:"id"`
	AppID        uint      `gorm:"not null;uniqueIndex:idx_mcp_aggregator_app_conn" json:"app_id"`
	ConnectionID uint      `gorm:"not null;uniqueIndex:idx_mcp_aggregator_app_conn;index" json:"connection_id"`
	TykAPIID     string    `gorm:"size:128;not null;index" json:"tyk_api_id"`
	ListenPath   string    `gorm:"size:512" json:"listen_path"`
	TykPolicyID  string    `gorm:"size:128" json:"tyk_policy_id,omitempty"`
	MembersJSON  string    `gorm:"column:members;type:text" json:"-"`
	MembersHash  string    `gorm:"size:64" json:"members_hash"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

func (MCPAggregator) TableName() string { return "mcp_aggregators" }

// MCPAggregatorMember is one upstream of an aggregator.
type MCPAggregatorMember struct {
	ServerID uint     `json:"server_id"`
	TykAPIID string   `json:"tyk_api_id"`
	Name     string   `json:"name"`
	Alias    string   `json:"alias"`
	Tools    []string `json:"tools,omitempty"`
}

// Members decodes the members as last saved.
func (a *MCPAggregator) Members() []MCPAggregatorMember {
	out := []MCPAggregatorMember{}
	if strings.TrimSpace(a.MembersJSON) != "" {
		_ = json.Unmarshal([]byte(a.MembersJSON), &out)
	}
	return out
}

// SetMembers encodes the members.
func (a *MCPAggregator) SetMembers(m []MCPAggregatorMember) {
	b, _ := json.Marshal(m)
	a.MembersJSON = string(b)
}
