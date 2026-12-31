package grpc

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"google.golang.org/protobuf/proto"
)

// ComputeSnapshotChecksum generates a deterministic SHA-256 checksum for a ConfigurationSnapshot.
// It excludes volatile fields (version, snapshot_time, checksum, timestamps, usage stats) to ensure
// the checksum only changes when actual configuration data changes.
//
// The checksum is computed from the protobuf-serialized bytes of the snapshot with
// deterministic marshaling enabled to ensure consistent byte order for maps and repeated fields.
func ComputeSnapshotChecksum(snapshot *pb.ConfigurationSnapshot) (string, error) {
	return computeSnapshotChecksum(snapshot, nil)
}

// computeSnapshotChecksum is ComputeSnapshotChecksum with normalize, when not
// nil, applied to the deterministic encoding before it is hashed: the hub
// swaps each secret's random-nonce ciphertext for a keyed digest of its
// plaintext there (snapshot_secret_digests.go).
func computeSnapshotChecksum(snapshot *pb.ConfigurationSnapshot, normalize func([]byte) []byte) (string, error) {
	if snapshot == nil {
		return "", fmt.Errorf("snapshot is nil")
	}

	// Create a copy with volatile fields cleared
	checksumSnapshot := proto.Clone(snapshot).(*pb.ConfigurationSnapshot)
	checksumSnapshot.Version = ""       // Exclude version (timestamp)
	checksumSnapshot.SnapshotTime = nil // Exclude timestamp
	checksumSnapshot.ReadAt = nil       // Exclude timestamp
	checksumSnapshot.Checksum = ""      // Exclude checksum itself

	// Clear volatile fields from nested LLMConfig messages
	for _, llm := range checksumSnapshot.Llms {
		llm.CreatedAt = nil
		llm.UpdatedAt = nil
	}

	// Exclude Apps from checksum entirely.
	// Apps are synced via pull-on-miss (out-of-band) which would cause checksum mismatches.
	// Apps are still included in the snapshot for initial sync, but don't affect the checksum.
	checksumSnapshot.Apps = nil

	// Exclude OAuth access tokens from the checksum as well. They are session
	// credentials with short lifetimes (OAUTH_ACCESS_TOKEN_TTL), the snapshot query
	// filters them by wall clock, and the edge enforces expiry itself on
	// lookup. Hashing them made the expected checksum drift every time a token
	// expired or was issued, flipping every edge to "pending" without any
	// administrator action. Tokens still travel in the snapshot.
	checksumSnapshot.AccessTokens = nil

	// Exclude the agent registry: connected edges get it on the token binding
	// stream (TokenBindingTable.agents) within seconds of a change, and the
	// heartbeat's agents_hash repairs a missed one, so no push is waiting.
	// Hashing it told administrators to push changes that were already live.
	// It travels here for an edge that starts. Edges released before the
	// stream carried it ignore this section too.
	checksumSnapshot.AgentApps = nil

	// Exclude OAuth clients: an edge gets the client of a token it does not
	// hold together with the token (ValidateAccessToken), and tokens are
	// excluded above. Clients register themselves (dynamic registration, an
	// issuer's first Workload Authorization Grant), so hashing them flipped
	// edges to "pending" at the next recompute, with nothing an
	// administrator had changed.
	checksumSnapshot.OauthClients = nil

	// The hub adds categories of known blocks by itself while the context ledger
	// runs. As with the tokens, that must not make edges "pending". An edge gets
	// them with its next configuration; until then it asks its classifier.
	if checksumSnapshot.ContextLedger != nil {
		checksumSnapshot.ContextLedger.KnownFingerprints = nil
	}

	// Clear volatile fields from nested FilterConfig messages
	for _, filter := range checksumSnapshot.Filters {
		filter.CreatedAt = nil
		filter.UpdatedAt = nil
	}

	// Clear volatile fields from nested PluginConfig messages
	for _, plugin := range checksumSnapshot.Plugins {
		plugin.CreatedAt = nil
		plugin.UpdatedAt = nil
	}

	// Clear volatile fields from nested ModelPriceConfig messages
	for _, price := range checksumSnapshot.ModelPrices {
		price.CreatedAt = nil
		price.UpdatedAt = nil
	}

	// Clear volatile fields from nested ModelRouterConfig messages
	for _, router := range checksumSnapshot.ModelRouters {
		router.CreatedAt = nil
		router.UpdatedAt = nil
	}

	for _, router := range checksumSnapshot.SemanticRouters {
		router.CreatedAt = nil
		router.UpdatedAt = nil
	}

	// Clear volatile fields from nested ToolConfig messages
	for _, tool := range checksumSnapshot.Tools {
		tool.CreatedAt = nil
		tool.UpdatedAt = nil
		// Which Apps hold the tool belongs to the Apps, excluded above. An
		// edge goes by each App's own list, which reaches it without a push.
		tool.AppIds = nil
	}

	// Clear volatile fields from nested DatasourceConfig messages
	for _, ds := range checksumSnapshot.Datasources {
		ds.CreatedAt = nil
		ds.UpdatedAt = nil
		ds.AppIds = nil // as for tools
	}

	// Use deterministic marshaling to ensure consistent byte order for maps and repeated fields
	opts := proto.MarshalOptions{Deterministic: true}
	data, err := opts.Marshal(checksumSnapshot)
	if err != nil {
		return "", fmt.Errorf("failed to marshal snapshot: %w", err)
	}
	if normalize != nil {
		data = normalize(data)
	}

	// Compute SHA-256 hash
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:]), nil
}

// VerifySnapshotChecksum verifies that a snapshot's checksum matches the computed checksum.
// Returns true if the checksums match, false otherwise.
func VerifySnapshotChecksum(snapshot *pb.ConfigurationSnapshot) (bool, error) {
	if snapshot == nil {
		return false, fmt.Errorf("snapshot is nil")
	}

	if snapshot.Checksum == "" {
		return false, fmt.Errorf("snapshot has no checksum")
	}

	computed, err := ComputeSnapshotChecksum(snapshot)
	if err != nil {
		return false, err
	}

	return computed == snapshot.Checksum, nil
}
