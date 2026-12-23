package services

import (
	"fmt"

	"github.com/rs/zerolog/log"
	"google.golang.org/protobuf/proto"

	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// The live SPIFFE bindings on the edge (TAS-84 znqr.401). Like the token
// binding table it says who may come in now: the control plane sends the
// bindings of agents that are served, under an enabled trust domain, within
// about a second of a change, and a JWT-SVID whose SPIFFE ID is not listed is
// refused. An edge that was sent none refuses them all. The list is stored
// (hubLists), so an edge restarted without its control plane goes by the last
// one it received.

// errSPIFFEBindingsUnread refuses JWT-SVIDs with 503 while the stored list
// cannot be read and the control plane has not sent another.
var errSPIFFEBindingsUnread = fmt.Errorf("%w: the stored SPIFFE bindings cannot be read; waiting for the control plane's", coresvc.ErrCredentialCheckUnavailable)

type spiffeBindings struct {
	apps map[string]uint32 // agent App by SPIFFE ID
	hash string            // tokenbinding.SPIFFEBindingsHash of apps; "" while unread
	// stored: a list is stored. An edge never sent a binding stores none.
	stored bool
}

func newSPIFFEBindings(list []*pb.SPIFFEBinding) spiffeBindings {
	b := spiffeBindings{apps: make(map[string]uint32, len(list)), hash: tokenbinding.SPIFFEBindingsHash(list)}
	for _, e := range list {
		if e != nil {
			b.apps[e.SpiffeId] = e.AppId
		}
	}
	return b
}

// loadSPIFFEBindings is the list stored in lists.
func loadSPIFFEBindings(lists *hubLists) spiffeBindings {
	msg := &pb.SPIFFEBindings{}
	found, err := lists.load(hubListSPIFFEBindings, msg)
	if err != nil {
		log.Error().Err(err).Msg("JWT-SVIDs are refused with 503 until the control plane sends its SPIFFE bindings")
		return spiffeBindings{stored: true}
	}
	b := newSPIFFEBindings(msg.Bindings)
	b.stored = found
	return b
}

// ApplySPIFFEBindings holds the SPIFFE bindings of a token binding message,
// and has them stored in the background. Apply calls it once it has accepted
// the message: a rejected one changes nothing here either. A control plane
// that serves SPIFFE bindings sends them with every full table, also when
// there are none. A full table without them comes from one that serves none
// (no 2.3 release does), so no workload is bound and every JWT-SVID is
// refused.
func (s *TokenBindingStore) ApplySPIFFEBindings(msg *pb.TokenBindingTable) {
	if msg.SpiffeBindings == nil && !msg.Full {
		return
	}
	list := tokenbinding.SPIFFEBindings(msg.SpiffeBindings.GetBindings())
	next := newSPIFFEBindings(list)
	s.mu.Lock()
	next.stored = s.spiffe.stored || len(list) > 0
	s.spiffe = next
	s.mu.Unlock()
	if !next.stored {
		return
	}
	s.lists.put(map[string]proto.Message{hubListSPIFFEBindings: &pb.SPIFFEBindings{Bindings: list}})
}

// SPIFFEBindingsHash is the hash of the SPIFFE bindings held, compared with
// HeartbeatResponse.spiffe_bindings_hash.
func (s *TokenBindingStore) SPIFFEBindingsHash() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.spiffe.hash
}

// liveSPIFFEBinding reports whether spiffeID is live as agent App appID.
func (s *TokenBindingStore) liveSPIFFEBinding(spiffeID string, appID uint32) (bool, error) {
	if s == nil {
		return false, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.spiffe.hash == "" {
		return false, errSPIFFEBindingsUnread
	}
	app, ok := s.spiffe.apps[spiffeID]
	return ok && app == appID, nil
}
