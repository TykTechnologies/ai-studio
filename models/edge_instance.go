package models

import (
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/fipsinfo"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// EdgeInstance represents a registered edge instance in hub-and-spoke mode
type EdgeInstance struct {
	gorm.Model
	ID            uint                   `json:"id" gorm:"primaryKey"`
	EdgeID        string                 `json:"edge_id" gorm:"uniqueIndex;not null"`
	Namespace     string                 `json:"namespace" gorm:"default:'';index:idx_edge_instances_namespace"`
	Version       string                 `json:"version"`
	BuildHash     string                 `json:"build_hash"`
	Metadata      map[string]interface{} `json:"metadata" gorm:"serializer:json"`
	LastHeartbeat *time.Time             `json:"last_heartbeat" gorm:"index:idx_edge_instances_heartbeat"`
	Status        string                 `json:"status" gorm:"default:'registered';index:idx_edge_instances_status"`
	SessionID     string                 `json:"session_id"`
	// OwnerNodeID is the Studio replica holding the edge's configuration
	// stream, and StreamSessionID identifies that stream. Writes that end a
	// stream are conditional on StreamSessionID, so a replica the edge has
	// left cannot overwrite the state its new replica recorded.
	OwnerNodeID     string `json:"owner_node_id" gorm:"size:128;index:idx_edge_instances_owner"`
	StreamSessionID string `json:"stream_session_id" gorm:"size:64"`
	// Sync tracking fields
	LoadedChecksum string     `json:"loaded_checksum" gorm:"size:64"`
	LoadedVersion  string     `json:"loaded_version" gorm:"size:64"`
	SyncStatus     string     `json:"sync_status" gorm:"size:20;default:'unknown';index:idx_edge_instances_sync_status"`
	LastSyncAck    *time.Time `json:"last_sync_ack"`
	// FIPS is the edge's FIPS 140-3 status from its registration and
	// heartbeats (pkg/fipsinfo); nil (unknown) for an edge that does not
	// report it, such as one released before the field.
	FIPS *fipsinfo.Status `json:"fips" gorm:"column:fips;serializer:json"`
	// LicenseState is EdgeLicenseStateUnlicensed for an edge whose
	// namespace holds no licensed slot (it gets no configuration); empty
	// otherwise.
	LicenseState string         `json:"license_state" gorm:"size:16;default:''"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	DeletedAt    gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type EdgeInstances []EdgeInstance

// UpdateFIPS records the edge's FIPS 140-3 status (nil: unknown).
func (e *EdgeInstance) UpdateFIPS(db *gorm.DB, status *fipsinfo.Status) error {
	e.FIPS = status
	return db.Model(e).Select("FIPS").Updates(&EdgeInstance{FIPS: status}).Error
}

// Edge instance status constants
const (
	EdgeStatusRegistered   = "registered"
	EdgeStatusConnected    = "connected"
	EdgeStatusDisconnected = "disconnected"
	EdgeStatusUnhealthy    = "unhealthy"
)

// EdgeLicenseStateUnlicensed marks an edge whose namespace holds no licensed
// slot (EdgeInstance.LicenseState).
const EdgeLicenseStateUnlicensed = "unlicensed"

// EdgeMetadataCapabilities is the registration metadata key under which an
// edge lists its capabilities, comma-separated.
const EdgeMetadataCapabilities = "capabilities"

// EdgeCapabilityProjects: the edge resolves personal project keys and
// X-Tyk-Project from synced project data (TAS-78/79). An edge without it
// refuses personal keys.
const EdgeCapabilityProjects = "projects_v1"

// EdgeCapabilityPersonalKeys: the edge resolves personal project keys, which
// it does only with full credential sync (EDGE_CREDENTIAL_SYNC=full). An
// edge with projects_v1 but without it refuses personal keys with 403
// personal_keys_unavailable (DESIGN section 9).
const EdgeCapabilityPersonalKeys = "personal_keys_v1"

// EdgeCapabilityIdentityRequirements: the edge reads the identity
// requirements of LLMs and datasources (TAS-123) and never serves a request
// that falls short of them (an edge without the Enterprise enforcement
// refuses every request to a resource that has any). The hub refuses to
// set identity requirements on a resource while an edge that would receive
// it does not report this: older edges ignore them.
const EdgeCapabilityIdentityRequirements = "identity_requirements_enforced"

// EdgeCapabilityIdentityRateLimits: the edge counts rate limit rules by
// signed-in user and by agent type (ratelimit.DimIdentityUserID,
// DimAgentType). An edge without it skips a rule that uses either, so the hub
// warns about it.
const EdgeCapabilityIdentityRateLimits = "identity_rate_limits_v1"

// EdgeCapabilityAgentIdentity: the edge resolves the agent type and session
// of every LLM request and reports them in its analytics pulse (TAS-99). The
// hub never requires it: records of other edges carry none.
const EdgeCapabilityAgentIdentity = "agent_identity_v1"

// EdgeCapabilityContextLedger: the edge writes the context ledger and sends
// it in its analytics pulse (TAS-103). The hub never requires it: calls
// through other edges are not covered.
const EdgeCapabilityContextLedger = "context_ledger_v1"

// EdgeCapabilityIdentityBudgets: the edge enforces budgets per signed-in
// user and per agent type (IdentityBudget). An edge without it, an older one
// or a Community Edition build, serves requests past such a budget, so the
// hub warns about it.
const EdgeCapabilityIdentityBudgets = "identity_budgets_v1"

// EdgeCapabilityExpectedAgentTypes: the edge applies a project's expected
// agent types (Project.ExpectedAgentTypes): it flags and refuses requests as
// the project says. An edge without it does neither, so the hub names it in the
// project's settings.
const EdgeCapabilityExpectedAgentTypes = "expected_agent_types_v1"

// EdgeCapabilityLogOnlyFilters: the edge runs a filter in log-only mode
// (Filter.Mode) without letting it change or refuse anything. An edge without
// it would enforce the filter, so while a namespace has one the hub leaves
// log-only filters out of that namespace's configuration, and names the edge
// on the filter.
const EdgeCapabilityLogOnlyFilters = "log_only_filters_v1"

// EdgeCapabilityLogOnlyBudgets: the edge lets requests over a log-only budget
// through and reports them. An edge without it is never told of such a budget:
// it neither enforces nor reports it, and Studio names the edge in the budget's
// settings.
const EdgeCapabilityLogOnlyBudgets = "log_only_budgets_v1"

// EdgeCapabilitySessionCaps: the edge enforces spend caps per coding session
// (SessionCap). An edge without it, an older one or a Community Edition build,
// serves sessions past their cap, so Studio names it where a cap is set.
const EdgeCapabilitySessionCaps = "session_caps_v1"

// EdgeCapabilitySessionClassCaps: the edge also enforces a cap for one class of
// sessions (SessionCap.AutonomyClass). An edge without it only has the caps for
// every session.
const EdgeCapabilitySessionClassCaps = "session_class_caps_v1"

// EdgeCapabilityBudgetDowngrade: the edge switches the requests of a used-up
// budget to a cheaper model where the budget says so
// (BudgetActionDowngrade). An older edge refuses them, if it enforces that budget,
// and a Community Edition build enforces none and serves them, also past the hard
// limit. So Studio names an edge without it where that is set.
const EdgeCapabilityBudgetDowngrade = "budget_downgrade_v1"

// HasCapability reports whether the edge listed capability in its last
// registration's metadata. Registration replaces the metadata, so an edge
// downgraded to a release without it no longer reports it.
func (e *EdgeInstance) HasCapability(capability string) bool {
	v, _ := e.Metadata[EdgeMetadataCapabilities].(string)
	for _, c := range strings.Split(v, ",") {
		if strings.TrimSpace(c) == capability {
			return true
		}
	}
	return false
}

// EdgesWithoutCapability returns the edges, other than disconnected ones, that
// did not report capability: those stored under one of namespaces (see
// NamespaceAliases), or all when none is given.
func EdgesWithoutCapability(db *gorm.DB, capability string, namespaces ...string) ([]EdgeInstance, error) {
	q := db.Where("status <> ?", EdgeStatusDisconnected)
	if len(namespaces) > 0 {
		q = q.Where("namespace IN ?", namespaces)
	}
	var edges []EdgeInstance
	if err := q.Find(&edges).Error; err != nil {
		return nil, err
	}
	return slices.DeleteFunc(edges, func(e EdgeInstance) bool { return e.HasCapability(capability) }), nil
}

// Edge sync status constants
const (
	EdgeSyncStatusInSync  = "in_sync"
	EdgeSyncStatusPending = "pending"
	EdgeSyncStatusUnknown = "unknown"
	EdgeSyncStatusStale   = "stale"
)

// NewEdgeInstance creates a new EdgeInstance
func NewEdgeInstance() *EdgeInstance {
	return &EdgeInstance{
		Status: EdgeStatusRegistered,
	}
}

// Get retrieves an edge instance by ID
func (e *EdgeInstance) Get(db *gorm.DB, id uint) error {
	return db.First(e, id).Error
}

// GetByEdgeID retrieves an edge instance by edge ID
func (e *EdgeInstance) GetByEdgeID(db *gorm.DB, edgeID string) error {
	return db.Where("edge_id = ?", edgeID).First(e).Error
}

// Create creates a new edge instance
func (e *EdgeInstance) Create(db *gorm.DB) error {
	return db.Create(e).Error
}

// Update updates an existing edge instance
func (e *EdgeInstance) Update(db *gorm.DB) error {
	return db.Save(e).Error
}

// Delete permanently deletes an edge instance
// We use hard delete (not soft delete) to allow edges to re-register with the same edge_id
func (e *EdgeInstance) Delete(db *gorm.DB) error {
	return db.Unscoped().Delete(e).Error
}

// UpdateHeartbeat updates the last heartbeat timestamp
func (e *EdgeInstance) UpdateHeartbeat(db *gorm.DB) error {
	now := time.Now()
	e.LastHeartbeat = &now
	return db.Model(e).Update("last_heartbeat", now).Error
}

// UpdateStatus updates the edge instance status
func (e *EdgeInstance) UpdateStatus(db *gorm.DB, status string) error {
	e.Status = status
	return db.Model(e).Update("status", status).Error
}

// IsHealthy checks if the edge instance is considered healthy
func (e *EdgeInstance) IsHealthy(maxAge time.Duration) bool {
	if e.LastHeartbeat == nil {
		return false
	}
	return time.Since(*e.LastHeartbeat) <= maxAge
}

// ListEdgesInNamespace returns all edges in a specific namespace, under
// any spelling of it (see NamespaceAliases).
func (edges *EdgeInstances) ListEdgesInNamespace(db *gorm.DB, namespace string) error {
	return db.Where("namespace IN ?", NamespaceAliases(namespace)).Order("created_at DESC").Find(edges).Error
}

// ListActiveEdges returns all active (connected/registered) edges
func (edges *EdgeInstances) ListActiveEdges(db *gorm.DB) error {
	return db.Where("status IN ?", []string{EdgeStatusConnected, EdgeStatusRegistered}).
		Order("created_at DESC").Find(edges).Error
}

// ListEdgesByStatus returns edges with a specific status
func (edges *EdgeInstances) ListEdgesByStatus(db *gorm.DB, status string) error {
	return db.Where("status = ?", status).Order("created_at DESC").Find(edges).Error
}

// CountEdgesInNamespace returns the count of edges in a specific namespace
func (e *EdgeInstance) CountEdgesInNamespace(db *gorm.DB, namespace string) (int64, error) {
	var count int64
	err := db.Model(&EdgeInstance{}).Where("namespace = ?", namespace).Count(&count).Error
	return count, err
}

// CountActiveEdges returns the count of active edges
func (e *EdgeInstance) CountActiveEdges(db *gorm.DB) (int64, error) {
	var count int64
	err := db.Model(&EdgeInstance{}).
		Where("status IN ?", []string{EdgeStatusConnected, EdgeStatusRegistered}).
		Count(&count).Error
	return count, err
}

// CleanupStaleEdges marks edges as disconnected if they haven't sent heartbeat in maxAge
func (e *EdgeInstance) CleanupStaleEdges(db *gorm.DB, maxAge time.Duration) error {
	cutoff := time.Now().Add(-maxAge)
	return db.Model(&EdgeInstance{}).
		Where("status = ? AND (last_heartbeat IS NULL OR last_heartbeat < ?)", EdgeStatusConnected, cutoff).
		Update("status", EdgeStatusDisconnected).Error
}

// UpdateSyncStatus updates the sync status for an edge. e holds the edge's
// stored state, which the update is compared with.
//
// The ack time (last_sync_ack, a pending-changes baseline when the
// namespace has no recorded push) advances only when the edge becomes
// in_sync or reports a new loaded checksum. A heartbeat from an edge that
// stays in sync on the same checksum leaves it alone: the namespace's
// expected checksum is recomputed after a change commits, so such a
// heartbeat can land after the change and would otherwise move the
// baseline past it, hiding the change from the pending views.
func (e *EdgeInstance) UpdateSyncStatus(db *gorm.DB, checksum, version, status string) error {
	updates := map[string]interface{}{
		"loaded_checksum": checksum,
		"loaded_version":  version,
		"sync_status":     status,
	}
	if status == EdgeSyncStatusInSync && (e.SyncStatus != EdgeSyncStatusInSync || e.LoadedChecksum != checksum || e.LastSyncAck == nil) {
		now := time.Now()
		e.LastSyncAck = &now
		updates["last_sync_ack"] = now
	}
	e.LoadedChecksum = checksum
	e.LoadedVersion = version
	e.SyncStatus = status
	return db.Model(e).Updates(updates).Error
}

// MarkEdgesAsPendingInNamespace marks all active edges in a namespace as pending sync
func (e *EdgeInstance) MarkEdgesAsPendingInNamespace(db *gorm.DB, namespace string) error {
	return db.Model(&EdgeInstance{}).
		Where("namespace IN ? AND status IN ?", NamespaceAliases(namespace), []string{EdgeStatusConnected, EdgeStatusRegistered}).
		Update("sync_status", EdgeSyncStatusPending).Error
}

// LatestSyncAck returns the edge in the namespace that most recently
// confirmed it was in sync with the namespace's configuration (its
// LastSyncAck, set only when its loaded checksum matched), or nil when no
// edge ever did. The pending-changes preview uses that ack as the reference
// point when no push was recorded: the configuration as of then reached an
// edge, whether or not the edge is connected now and whatever changed since
// (a change moves the namespace to a new checksum, so requiring the current
// one reported everything as never pushed after any edit, and requiring a
// connected edge did so whenever the edges were offline).
func (e *EdgeInstance) LatestSyncAck(db *gorm.DB, namespace string) (*EdgeInstance, error) {
	var edge EdgeInstance
	err := db.Where("namespace IN ? AND last_sync_ack IS NOT NULL", NamespaceAliases(namespace)).
		Order("last_sync_ack DESC").First(&edge).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &edge, nil
}

// CountEdgesBySyncStatus returns the count of edges by sync status in a namespace
func (e *EdgeInstance) CountEdgesBySyncStatus(db *gorm.DB, namespace string) (map[string]int64, error) {
	type Result struct {
		SyncStatus string
		Count      int64
	}
	var results []Result

	query := db.Model(&EdgeInstance{}).
		Select("sync_status, COUNT(*) as count").
		Where("status IN ?", []string{EdgeStatusConnected, EdgeStatusRegistered})

	if namespace != "" {
		query = query.Where("namespace IN ?", NamespaceAliases(namespace))
	}

	err := query.Group("sync_status").Scan(&results).Error
	if err != nil {
		return nil, err
	}

	counts := make(map[string]int64)
	for _, r := range results {
		counts[r.SyncStatus] = r.Count
	}
	return counts, nil
}

// ListEdgesBySyncStatus returns edges with a specific sync status
func (edges *EdgeInstances) ListEdgesBySyncStatus(db *gorm.DB, syncStatus string) error {
	return db.Where("sync_status = ? AND status IN ?", syncStatus, []string{EdgeStatusConnected, EdgeStatusRegistered}).
		Order("created_at DESC").Find(edges).Error
}

// ClaimEdgeStream records that nodeID now holds the edge's configuration
// stream, identified by session. The newest stream always wins: an edge has
// one live stream at a time, so a new one means the old one is gone.
// It reports whether the edge exists.
func ClaimEdgeStream(db *gorm.DB, edgeID, nodeID, session string) (bool, error) {
	now := time.Now()
	res := db.Model(&EdgeInstance{}).Where("edge_id = ?", edgeID).Updates(map[string]interface{}{
		"owner_node_id":     nodeID,
		"stream_session_id": session,
		"status":            EdgeStatusConnected,
		"last_heartbeat":    now,
	})
	return res.RowsAffected > 0, res.Error
}

// ReleaseEdgeStream records that the stream identified by session has
// ended, but only if it is still the edge's current stream: when the edge
// has already reconnected (to this replica or another), the newer stream's
// state is left alone. It reports whether it changed anything.
func ReleaseEdgeStream(db *gorm.DB, edgeID, session string) (bool, error) {
	if session == "" {
		return false, nil
	}
	res := db.Model(&EdgeInstance{}).Where("edge_id = ? AND stream_session_id = ?", edgeID, session).Updates(map[string]interface{}{
		"owner_node_id":     "",
		"stream_session_id": "",
		"status":            EdgeStatusDisconnected,
	})
	return res.RowsAffected > 0, res.Error
}

// TouchEdgeStream records a heartbeat received on the stream identified by
// session. If the row has lost its owner (a stale sweep cleared it, or the
// row was written by something else), the heartbeat proves this stream is
// the edge's live one, so it re-claims it. It never takes over from a
// different session. It reports whether it re-claimed.
func TouchEdgeStream(db *gorm.DB, edgeID, nodeID, session string) (reclaimed bool, err error) {
	now := time.Now()
	if err := db.Model(&EdgeInstance{}).Where("edge_id = ?", edgeID).Update("last_heartbeat", now).Error; err != nil {
		return false, err
	}
	if session == "" {
		return false, nil
	}
	res := db.Model(&EdgeInstance{}).
		Where("edge_id = ?", edgeID).
		Where("(stream_session_id = '' OR stream_session_id IS NULL OR stream_session_id = ?)", session).
		Where("(owner_node_id <> ? OR owner_node_id IS NULL OR stream_session_id <> ? OR stream_session_id IS NULL OR status <> ?)", nodeID, session, EdgeStatusConnected).
		Updates(map[string]interface{}{
			"owner_node_id":     nodeID,
			"stream_session_id": session,
			"status":            EdgeStatusConnected,
		})
	return res.RowsAffected > 0, res.Error
}
