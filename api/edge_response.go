package api

import "time"

// The edge response types are shared by the Community and Enterprise handlers.
// swag ignores build tags and picks at random between two types of one name,
// so a type that is in the API docs must not be defined once per edition.

// EdgeResponse represents an edge instance in API responses
type EdgeResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		EdgeID        string                 `json:"edge_id"`
		Namespace     string                 `json:"namespace"`
		Version       string                 `json:"version"`
		BuildHash     string                 `json:"build_hash"`
		Metadata      map[string]interface{} `json:"metadata"`
		LastHeartbeat *time.Time             `json:"last_heartbeat"`
		Status        string                 `json:"status"`
		SessionID     string                 `json:"session_id"`
		// Sync status fields for configuration sync tracking
		SyncStatus     string     `json:"sync_status"`
		LoadedChecksum string     `json:"loaded_checksum"`
		LoadedVersion  string     `json:"loaded_version"`
		LastSyncAck    *time.Time `json:"last_sync_ack"`
		CreatedAt      time.Time  `json:"created_at"`
		UpdatedAt      time.Time  `json:"updated_at"`
		EdgeOwner
		EdgeFIPS
		EdgeLicence
	} `json:"attributes"`
}

// EdgeListResponse represents a list of edges
type EdgeListResponse struct {
	Data []EdgeResponse `json:"data"`
	Meta struct {
		TotalCount int64 `json:"total_count"`
		TotalPages int   `json:"total_pages"`
		PageSize   int   `json:"page_size"`
		PageNumber int   `json:"page_number"`
	} `json:"meta"`
}
