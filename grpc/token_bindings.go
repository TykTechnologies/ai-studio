package grpc

import (
	"fmt"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The token binding table (TAS-51, features/TokenAuth.md): which issuer
// client (issuer, tenant, client) authenticates as which App, per edge
// namespace. Like Apps it is outside the snapshot and its checksum; it
// travels on the SubscribeToChanges stream:
//
//   - the full table when the stream opens and whenever the edge asks
//     (EdgeMessage.token_binding_request);
//   - a delta, from the table this replica last sent that edge, when the
//     table changes (system.token_bindings.changed, relayed to every
//     replica; each pushes to the edges it holds, debounced);
//   - its hash on every heartbeat response, so an edge that missed a
//     change asks for the full table within a heartbeat.
//
// An edge applies a delta only onto the table whose hash is its base_hash.

// tokenBindingsDebounce is how long a change waits for others before the
// tables are pushed.
const tokenBindingsDebounce = time.Second

// edgeTokenBindings is what this replica last sent one edge.
type edgeTokenBindings struct {
	mu   sync.Mutex
	sent tokenbinding.Table // nil: nothing sent yet
	hash string
}

// liveTokenBindings reads the table of a canonical namespace
// (models.CanonicalNamespace, never ""): the approved bindings of the active
// Apps the namespace's edges may serve, global Apps and the namespace's own.
// As in snapshot_guardrail_exceptions, the default namespace also matches
// Apps whose namespace is 'default'.
func liveTokenBindings(db *gorm.DB, namespace string) (tokenbinding.Table, error) {
	var rows []models.AppTokenBinding
	q := db.Model(&models.AppTokenBinding{}).
		Joins("JOIN apps ON apps.id = app_token_bindings.app_id AND apps.deleted_at IS NULL").
		Where("app_token_bindings.approval_status = ? AND apps.is_active = ?", models.TokenBindingApproved, true)
	q = q.Where("(apps.namespace = '' OR apps.namespace = ?)", namespace)
	if err := q.Select("app_token_bindings.issuer_id", "app_token_bindings.tenant_id", "app_token_bindings.client_id", "app_token_bindings.app_id").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(tokenbinding.Table, len(rows))
	for _, r := range rows {
		out[tokenbinding.Key{IssuerID: uint32(r.IssuerID), TenantID: r.TenantID, ClientID: r.ClientID}] = uint32(r.AppID)
	}
	return out, nil
}

// sendTokenBindings sends edge, on stream (the edge's current stream, read
// by the caller: a disconnected edge's Stream is nil), its namespace's
// table: in full when full is set or nothing was sent yet, else the delta
// from what was sent, and nothing when that is unchanged. The table is read
// under the edge's lock, so a full table and a delta sent at the same time
// leave in the order they were read.
func (s *ControlServer) sendTokenBindings(edge *EdgeInstanceConnection, stream pb.ConfigurationSyncService_SubscribeToChangesServer, full bool) error {
	if stream == nil {
		return fmt.Errorf("edge %s has no stream", edge.EdgeID)
	}
	tb := &edge.tokenBindings
	tb.mu.Lock()
	defer tb.mu.Unlock()
	table, err := liveTokenBindings(s.db, models.CanonicalNamespace(edge.Namespace))
	if err != nil {
		return fmt.Errorf("read the token binding table: %w", err)
	}
	hash := table.Hash()
	var msg *pb.TokenBindingTable
	switch {
	case full || tb.sent == nil:
		msg = tokenbinding.Full(table)
	case tb.hash == hash:
		return nil
	default:
		msg = tokenbinding.Delta(tb.sent, tb.hash, table)
	}
	if err := stream.Send(&pb.ControlMessage{Message: &pb.ControlMessage_TokenBindings{TokenBindings: msg}}); err != nil {
		// Unknown to us now: the next send is in full.
		tb.sent, tb.hash = nil, ""
		return err
	}
	tb.sent, tb.hash = table, hash
	return nil
}

// tokenBindingHash is the hash of a namespace's table for a heartbeat
// response; "" when it cannot be read (the edge then keeps its table).
func (s *ControlServer) tokenBindingHash(namespace string) string {
	table, err := liveTokenBindings(s.db, models.CanonicalNamespace(namespace))
	if err != nil {
		logger.Log.Warn().Err(err).Str("namespace", namespace).Msg("Failed to read the token binding table for a heartbeat")
		return ""
	}
	return table.Hash()
}

// tokenBindingsChanged schedules a push of the tables to this replica's
// edges, once per tokenBindingsDebounce.
func (s *ControlServer) tokenBindingsChanged() {
	s.tokenBindingsPushMu.Lock()
	defer s.tokenBindingsPushMu.Unlock()
	if s.tokenBindingsPushTimer != nil {
		return
	}
	s.tokenBindingsPushTimer = time.AfterFunc(tokenBindingsDebounce, func() {
		s.tokenBindingsPushMu.Lock()
		s.tokenBindingsPushTimer = nil
		s.tokenBindingsPushMu.Unlock()
		s.pushTokenBindings()
	})
}

// pushTokenBindings sends each edge connected to this replica what changed
// in its namespace's table. A disconnected edge (its Stream nil until the
// stale sweep removes it) is skipped: it gets the full table when it
// registers again.
func (s *ControlServer) pushTokenBindings() {
	type target struct {
		edge   *EdgeInstanceConnection
		stream pb.ConfigurationSyncService_SubscribeToChangesServer
	}
	s.edgeMutex.RLock()
	targets := make([]target, 0, len(s.edgeConnections))
	for _, e := range s.edgeConnections {
		if s.isEdgeStreamActive(e) {
			targets = append(targets, target{e, e.Stream})
		}
	}
	s.edgeMutex.RUnlock()

	for _, t := range targets {
		edge := t.edge
		if err := s.sendTokenBindings(edge, t.stream, false); err != nil {
			// The edge catches up from the heartbeat hash.
			logger.Log.Warn().Err(err).Str("edge_id", edge.EdgeID).Msg("Failed to send the token binding table; the edge catches up at its next heartbeat")
		}
	}
}
