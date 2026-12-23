// Package tokenbinding is the token binding table of native token
// authentication (TAS-51): which issuer client
// (issuer, tenant, client) authenticates as which App. The hub computes it
// per edge namespace and sends it on the SubscribeToChanges stream, in full
// or as deltas (pb.TokenBindingTable); the edge applies them. Both sides
// hash it the same way, so an edge that missed a change sees its hash
// differ and asks for the full table.
package tokenbinding

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// Key identifies a client.
type Key struct {
	IssuerID uint32
	TenantID string
	ClientID string
}

// Binding is the App a client is bound to.
type Binding struct {
	AppID uint32
	// Off: the App is not served now (pb.TokenBinding.app_off): the client
	// is refused, not unknown.
	Off bool
}

// Table maps clients to their Apps.
type Table map[Key]Binding

// FromProto builds a table from bindings.
func FromProto(bindings []*pb.TokenBinding) Table {
	t := make(Table, len(bindings))
	for _, b := range bindings {
		if b == nil {
			continue
		}
		t[Key{b.IssuerId, b.TenantId, b.ClientId}] = Binding{AppID: b.AppId, Off: b.AppOff}
	}
	return t
}

// Sorted lists the table by issuer, tenant and client.
func (t Table) Sorted() []*pb.TokenBinding {
	out := make([]*pb.TokenBinding, 0, len(t))
	for k, app := range t {
		out = append(out, &pb.TokenBinding{IssuerId: k.IssuerID, TenantId: k.TenantID, ClientId: k.ClientID, AppId: app.AppID, AppOff: app.Off})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.IssuerId != b.IssuerId {
			return a.IssuerId < b.IssuerId
		}
		if a.TenantId != b.TenantId {
			return a.TenantId < b.TenantId
		}
		return a.ClientId < b.ClientId
	})
	return out
}

// Hash is SHA-256 over the sorted entries, hex.
func (t Table) Hash() string {
	return hashSorted(t.Sorted())
}

// hashSorted is Hash over entries already in Sorted's order.
func hashSorted(sorted []*pb.TokenBinding) string {
	h := sha256.New()
	for _, b := range sorted {
		// Lengths first: tenant and client ids are free text.
		fmt.Fprintf(h, "%d:%d:%s%d:%s%d %t\n", b.IssuerId, len(b.TenantId), b.TenantId, len(b.ClientId), b.ClientId, b.AppId, b.AppOff)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Full is the message carrying the whole table.
func Full(t Table) *pb.TokenBindingTable {
	sorted := t.Sorted()
	return &pb.TokenBindingTable{Full: true, Bindings: sorted, Hash: hashSorted(sorted)}
}

// Delta is the message that turns old (whose hash is oldHash) into
// updated.
func Delta(old Table, oldHash string, updated Table) *pb.TokenBindingTable {
	changed := Table{}
	for k, app := range updated {
		if prev, ok := old[k]; !ok || prev != app {
			changed[k] = app
		}
	}
	removed := Table{}
	for k := range old {
		if _, ok := updated[k]; !ok {
			removed[k] = Binding{}
		}
	}
	return &pb.TokenBindingTable{
		Bindings: changed.Sorted(),
		Removed:  removed.Sorted(),
		BaseHash: oldHash,
		Hash:     updated.Hash(),
	}
}

// ErrNeedFull: a delta cannot be applied (it is for another table, or the
// result does not have its hash); the edge asks for the full table.
var ErrNeedFull = errors.New("token binding delta does not apply; the full table is needed")

// ErrNotStored: a table was accepted and is in use, but could not be stored.
var ErrNotStored = errors.New("the token binding table is used but not stored")

// Apply returns the table msg makes of current (whose hash is
// currentHash); current is not changed. A full table replaces it. A delta
// applies only onto the table it was made from, and only if the result
// has the hash it names; otherwise ErrNeedFull.
func Apply(current Table, currentHash string, msg *pb.TokenBindingTable) (Table, error) {
	if msg == nil {
		return nil, fmt.Errorf("no token binding table")
	}
	if msg.Full {
		next := FromProto(msg.Bindings)
		if msg.Hash != "" && next.Hash() != msg.Hash {
			return nil, fmt.Errorf("full token binding table does not match its hash")
		}
		return next, nil
	}
	if msg.BaseHash != currentHash {
		return nil, ErrNeedFull
	}
	next := make(Table, len(current)+len(msg.Bindings))
	for k, v := range current {
		next[k] = v
	}
	// Nil entries are skipped; the hash check below refuses a delta they
	// made wrong.
	for _, b := range msg.Removed {
		if b != nil {
			delete(next, Key{b.IssuerId, b.TenantId, b.ClientId})
		}
	}
	for _, b := range msg.Bindings {
		if b != nil {
			next[Key{b.IssuerId, b.TenantId, b.ClientId}] = Binding{AppID: b.AppId, Off: b.AppOff}
		}
	}
	if next.Hash() != msg.Hash {
		return nil, ErrNeedFull
	}
	return next, nil
}

// AgentStatus is a namespace's suspended or revoked agent App ids, sorted
// and without repeats (TokenBindingTable.suspended_agent_apps, TAS-124).
func AgentStatus(ids []uint32) []uint32 {
	out := append([]uint32(nil), ids...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	n := 0
	for i, id := range out {
		if i == 0 || id != out[n-1] {
			out[n] = id
			n++
		}
	}
	return out[:n]
}

// AgentStatusHash is the hash of a suspended agent App list
// (HeartbeatResponse.agent_status_hash), in any order. It is never empty:
// an edge that holds no list has "", which differs from every hash.
func AgentStatusHash(ids []uint32) string {
	h := sha256.New()
	h.Write([]byte("agents\n"))
	for _, id := range AgentStatus(ids) {
		fmt.Fprintf(h, "%d\n", id)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// AgentsHash is the hash of a namespace's agent Apps
// (HeartbeatResponse.agents_hash), in the order the control plane sends
// them (by App id, each App's bindings sorted), which the edge keeps. It is
// never empty: an edge that holds none has "", which differs from every
// hash.
func AgentsHash(agents []*pb.AgentAppConfig) string {
	h := sha256.New()
	h.Write([]byte("agent-apps\n"))
	for _, a := range agents {
		if a == nil {
			continue
		}
		fmt.Fprintf(h, "%d %q %q %q %q %t %q\n", a.AppId, a.Name, a.AgentType, a.Status, a.MinAssurance, a.MayAssertSubject, a.AssertSubjectPattern)
		for _, b := range a.Bindings {
			if b != nil {
				fmt.Fprintf(h, " %q %d %q %q\n", b.Kind, b.IssuerId, b.TenantId, b.Value)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// SPIFFEBindings sorts a namespace's live SPIFFE bindings
// (TokenBindingTable.spiffe_bindings, TAS-84 znqr.401) by SPIFFE ID.
func SPIFFEBindings(bindings []*pb.SPIFFEBinding) []*pb.SPIFFEBinding {
	out := slices.DeleteFunc(slices.Clone(bindings), func(b *pb.SPIFFEBinding) bool { return b == nil })
	slices.SortFunc(out, func(a, b *pb.SPIFFEBinding) int {
		return cmp.Or(cmp.Compare(a.SpiffeId, b.SpiffeId), cmp.Compare(a.AppId, b.AppId))
	})
	return out
}

// SPIFFEBindingsHash is the hash of a SPIFFE binding list
// (HeartbeatResponse.spiffe_bindings_hash), in any order. No bindings are
// "none", also on an edge that was never sent any: it refuses every JWT-SVID
// either way, so it need not ask.
func SPIFFEBindingsHash(bindings []*pb.SPIFFEBinding) string {
	sorted := SPIFFEBindings(bindings)
	if len(sorted) == 0 {
		return "none"
	}
	h := sha256.New()
	h.Write([]byte("spiffe\n"))
	for _, b := range sorted {
		fmt.Fprintf(h, "%q %d\n", b.SpiffeId, b.AppId)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// UserLinks sorts a namespace's token user links
// (TokenBindingTable.user_links, TAS-84 znqr.27) by issuer and subject,
// dropping nil entries and repeats of an issuer's subject (the first
// kept), so both sides hash the same list.
func UserLinks(links []*pb.TokenUserLink) []*pb.TokenUserLink {
	out := make([]*pb.TokenUserLink, 0, len(links))
	for _, l := range links {
		if l != nil {
			out = append(out, l)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.IssuerId != b.IssuerId {
			return a.IssuerId < b.IssuerId
		}
		return a.Subject < b.Subject
	})
	n := 0
	for i, l := range out {
		if i > 0 && l.IssuerId == out[n-1].IssuerId && l.Subject == out[n-1].Subject {
			continue
		}
		out[n] = l
		n++
	}
	return out[:n]
}

// UserLinksHash is the hash of a token user link list
// (HeartbeatResponse.user_links_hash), in any order. It is never empty: an
// edge that holds no list has "", which differs from every hash.
func UserLinksHash(links []*pb.TokenUserLink) string {
	h := sha256.New()
	h.Write([]byte("user-links\n"))
	for _, l := range UserLinks(links) {
		fmt.Fprintf(h, "%d %q %q %d %d %t %t", l.IssuerId, l.IssuerKey, l.Subject, l.UserId, l.DefaultProjectId, l.HasMemberApp, l.Disabled)
		e := Entitlements(l.Entitlements)
		fmt.Fprintf(h, " %t %v %v %v %v %v\n", e.Unrestricted, e.LLMs, e.Datasources, e.Tools, e.ModelRouters, e.SemanticRouters)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// UserGroupsHash is the hash of the groups a token user link list carries
// (HeartbeatResponse.user_groups_hash, TAS-84 znqr.312), in any order. Like
// UserLinksHash it is never empty; that one leaves the groups out, as edges
// and control planes that predate them do. When the token was issued is left
// out too: it moves with every newer token that has the same groups, and an
// edge that holds an older time only asks the control plane more often. With
// the time in it, every edge would fetch the whole list for each such token.
func UserGroupsHash(links []*pb.TokenUserLink) string {
	h := sha256.New()
	h.Write([]byte("user-groups\n"))
	for _, l := range UserLinks(links) {
		if g := l.Groups; g != nil {
			fmt.Fprintf(h, "%d %q %d %v\n", l.IssuerId, l.Subject, g.IssuerId, g.GroupIds)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// LegacyUserLinksHash is UserLinksHash as a control plane that predates
// has_member_app and the entitlements computes it
// (TokenBindingTable.entitlements_set false): an edge holding that
// control plane's links compares with it, so it does not ask for the full
// table at every heartbeat.
func LegacyUserLinksHash(links []*pb.TokenUserLink) string {
	h := sha256.New()
	h.Write([]byte("user-links\n"))
	for _, l := range UserLinks(links) {
		fmt.Fprintf(h, "%d %q %q %d %d\n", l.IssuerId, l.IssuerKey, l.Subject, l.UserId, l.DefaultProjectId)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Entitlements is a token user link's entitlements (TAS-84 znqr.25),
// normalized: none (nil) entitles to nothing.
func Entitlements(e *pb.UserEntitlements) *delegation.Entitlements {
	out := &delegation.Entitlements{}
	if e == nil {
		return out
	}
	out.Unrestricted = e.Unrestricted
	out.LLMs = uints(e.LlmIds)
	out.Datasources = uints(e.DatasourceIds)
	out.Tools = uints(e.ToolIds)
	out.ModelRouters = uints(e.ModelRouterIds)
	out.SemanticRouters = uints(e.SemanticRouterIds)
	return out.Normalize()
}

// EntitlementsPB is e as sent with a token user link, normalized.
func EntitlementsPB(e *delegation.Entitlements) *pb.UserEntitlements {
	if e == nil {
		return nil
	}
	n := *e
	// MCP servers are the Studio preview's only: the edges serve none, so
	// no edge is sent an MCP server ID (UserEntitlements has no field for
	// them either).
	n.MCPServers = nil
	n.Normalize()
	return &pb.UserEntitlements{
		Unrestricted:      n.Unrestricted,
		LlmIds:            uint32s(n.LLMs),
		DatasourceIds:     uint32s(n.Datasources),
		ToolIds:           uint32s(n.Tools),
		ModelRouterIds:    uint32s(n.ModelRouters),
		SemanticRouterIds: uint32s(n.SemanticRouters),
	}
}

func uints(ids []uint32) []uint {
	if len(ids) == 0 {
		return nil
	}
	out := make([]uint, len(ids))
	for i, id := range ids {
		out[i] = uint(id)
	}
	return out
}

func uint32s(ids []uint) []uint32 {
	if len(ids) == 0 {
		return nil
	}
	out := make([]uint32, len(ids))
	for i, id := range ids {
		out[i] = uint32(id)
	}
	return out
}
