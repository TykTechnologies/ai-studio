// Package tokenbinding is the token binding table of native token
// authentication (TAS-51): which issuer client
// (issuer, tenant, client) authenticates as which App. The hub computes it
// per edge namespace and sends it on the SubscribeToChanges stream, in full
// or as deltas (pb.TokenBindingTable); the edge applies them. Both sides
// hash it the same way, so an edge that missed a change sees its hash
// differ and asks for the full table.
package tokenbinding

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"

	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// Key identifies a client.
type Key struct {
	IssuerID uint32
	TenantID string
	ClientID string
}

// Table maps clients to App ids.
type Table map[Key]uint32

// FromProto builds a table from bindings.
func FromProto(bindings []*pb.TokenBinding) Table {
	t := make(Table, len(bindings))
	for _, b := range bindings {
		if b == nil {
			continue
		}
		t[Key{b.IssuerId, b.TenantId, b.ClientId}] = b.AppId
	}
	return t
}

// Sorted lists the table by issuer, tenant and client.
func (t Table) Sorted() []*pb.TokenBinding {
	out := make([]*pb.TokenBinding, 0, len(t))
	for k, app := range t {
		out = append(out, &pb.TokenBinding{IssuerId: k.IssuerID, TenantId: k.TenantID, ClientId: k.ClientID, AppId: app})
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
		fmt.Fprintf(h, "%d:%d:%s%d:%s%d\n", b.IssuerId, len(b.TenantId), b.TenantId, len(b.ClientId), b.ClientId, b.AppId)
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
			removed[k] = 0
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
			next[Key{b.IssuerId, b.TenantId, b.ClientId}] = b.AppId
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
		fmt.Fprintf(h, "%d %q %q %d %d\n", l.IssuerId, l.IssuerKey, l.Subject, l.UserId, l.DefaultProjectId)
	}
	return hex.EncodeToString(h.Sum(nil))
}
