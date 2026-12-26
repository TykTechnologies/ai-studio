package tykmcp

import (
	"context"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// AggregatorPreparer is implemented by a Service that leaves the change a
// server's proxy needs for MCP aggregators to people who may push the server.
// The change affects every App that uses the server and cannot be undone in AI
// Studio. It is apart from Service, so each side builds without the other.
type AggregatorPreparer interface {
	// SetAppAggregatorAs is SetAppAggregator for a person who may change the
	// proxies of the servers in the Workspaces that mayChange allows. It gets
	// a server's workspace_id as stored (0 is the Default workspace). The
	// other servers that need a change are left out, with the reason.
	SetAppAggregatorAs(ctx context.Context, actor Actor, appID, connectionID uint, enabled bool, mayChange func(workspaceID uint) bool) (*AppAggregatorView, error)
	// AggregatorPreparation says whether PrepareForAggregators has something
	// to do for the server. If aggregators cannot call it and AI Studio
	// cannot change that, needed is false and reason says why.
	AggregatorPreparation(ctx context.Context, serverID uint) (needed bool, reason string, err error)
	// PrepareForAggregators changes the server's proxy, and lets it join the
	// aggregators that wait for it. The caller has checked the permission to
	// push the server.
	PrepareForAggregators(ctx context.Context, actor Actor, serverID uint) (*models.MCPServerResponse, error)
}

// AggregatorPreparation is the answer of GET
// /mcp-servers/{id}/prepare-aggregator.
type AggregatorPreparation struct {
	// Needed says that an administrator has to prepare the server before an
	// App's MCP aggregator can call it.
	Needed bool `json:"needed"`
	// Reason says why aggregators cannot call the server although there is
	// nothing to prepare.
	Reason string `json:"reason,omitempty"`
}
