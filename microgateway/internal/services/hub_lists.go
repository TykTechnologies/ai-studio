package services

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/protobuf/proto"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// The lists a control plane sends outside the configuration snapshot, and
// an edge must still go by after a restart without it (TAS-84 v8zi): the
// last one of each kind, stored whole (database.HubList).
//
// A list takes effect in memory first (a suspension must not wait for the
// disk) and is stored right after, in the background, again until it is.
// An edge that is stopped stores what is left first; one that crashes before
// a list is stored starts from the one before it.
//
// Gateway processes that share an edge database each store what they
// receive, and the last writer wins. They receive the same lists, so the
// row ends up the same; one that is behind replaces a newer list only until
// it receives that list itself.

// The kinds of list.
const (
	// hubListAgents is every agent App (TokenBindingTable.agents).
	hubListAgents = "agents"
	// hubListSuspendedAgents is TokenBindingTable.suspended_agent_apps.
	hubListSuspendedAgents = "suspended_agents"
	// hubListSentAgents is the agent Apps sent on request
	// (AppConfig.agent) that the agents list does not have yet.
	hubListSentAgents = "sent_agents"
	// hubListSPIFFEBindings is TokenBindingTable.spiffe_bindings.
	hubListSPIFFEBindings = "spiffe_bindings"
)

const (
	hubListInfo = "hub-list-v1"
	// hubListWriteTimeout ends a write. On a locked SQLite database it ends
	// only after its busy timeout (pkg/sqlitedsn), if that is longer.
	hubListWriteTimeout = 2 * time.Second
	hubListRetryMax     = 30 * time.Second
)

// hubListRetryMin is a variable for tests.
var hubListRetryMin = time.Second

// hubLists stores the lists of one database.
type hubLists struct {
	db     *gorm.DB
	sealer *snapshotSealer
	// namespace is the edge's: a row of another one counts as none.
	namespace string
	stop      context.Context
	cancel    context.CancelFunc

	// writeMu is held over a write, mu over the maps only.
	writeMu sync.Mutex
	mu      sync.Mutex
	// want is the latest list of each kind, stored the hash of the row.
	want     map[string]wantedList
	stored   map[string]string
	retrying bool
	wake     chan struct{} // ends the wait between background writes
}

type wantedList struct {
	data []byte
	hash string
}

// newHubLists is nil, which stores and loads nothing, on a database without
// a snapshot store (a gateway that is no edge).
func newHubLists(db *gorm.DB, namespace string) *hubLists {
	sealer, ok := sealerOf(db, "the lists of the control plane (suspended agents)")
	if !ok {
		return nil
	}
	l := &hubLists{db: db, sealer: sealer, namespace: namespace, want: map[string]wantedList{}, stored: map[string]string{}, wake: make(chan struct{}, 1)}
	l.stop, l.cancel = context.WithCancel(context.Background())
	return l
}

// close ends the background writes, after a last one of what is not stored
// yet, so that an edge that is stopped starts again from the latest lists.
func (l *hubLists) close() {
	if l == nil {
		return
	}
	l.cancel()
	// Waits for a write in progress, which may be of an older list.
	if err := l.flush(); err != nil {
		log.Error().Err(err).Msg("The control plane's latest lists are not stored: a start without the control plane goes by older ones")
	}
}

// put has the latest lists stored, by kind, unless the rows have them
// already. It never waits for the database: a locked or slow one must hold
// up neither a request nor the control plane's next message. A list that
// cannot be stored is written again until it is.
func (l *hubLists) put(lists map[string]proto.Message) {
	if l == nil {
		return
	}
	changed := false
	for kind, msg := range lists {
		c, err := l.note(kind, msg)
		if err != nil {
			log.Error().Err(err).Msg("Control plane list not stored")
		}
		changed = changed || c
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.settledLocked():
	case !l.retrying:
		l.retrying = true
		go l.write()
	case changed:
		select {
		case l.wake <- struct{}{}:
		default:
		}
	}
}

// note makes msg the latest list of kind, and reports whether it is another
// one than before.
func (l *hubLists) note(kind string, msg proto.Message) (bool, error) {
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(msg)
	if err != nil {
		return false, fmt.Errorf("encode the control plane's list %q: %w", kind, err)
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	l.mu.Lock()
	defer l.mu.Unlock()
	changed := l.want[kind].hash != hash
	l.want[kind] = wantedList{data: data, hash: hash}
	return changed, nil
}

// flush writes the lists whose row is not the latest. Writes are one at a
// time and each takes the latest list, so an older one never replaces it.
func (l *hubLists) flush() error {
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), hubListWriteTimeout)
	defer cancel()
	l.mu.Lock()
	var rows []database.HubList
	now := time.Now().UTC().Truncate(time.Second)
	for kind, w := range l.want {
		if l.stored[kind] != w.hash {
			rows = append(rows, database.HubList{Kind: kind, Hash: w.hash, Namespace: l.namespace, StoredAt: now, Data: w.data})
		}
	}
	l.mu.Unlock()
	var failed error
	for i := range rows {
		row := &rows[i]
		row.Data = l.sealer.aead.Seal(nil, nil, row.Data, hubListAAD(row))
		err := l.db.WithContext(ctx).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "kind"}}, UpdateAll: true}).Create(row).Error
		if err := database.NoteWrite(database.WriteHubLists, err); err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		l.mu.Lock()
		l.stored[row.Kind] = row.Hash
		l.mu.Unlock()
	}
	return failed
}

// write writes until every row is the latest, or l is closed.
func (l *hubLists) write() {
	wait := hubListRetryMin
	for {
		err := l.flush()
		if l.settled(err) {
			return
		}
		if err == nil {
			continue // a newer list came meanwhile
		}
		if l.stop.Err() == nil {
			log.Error().Err(err).Dur("retry_in", wait).Msg("The control plane's latest lists are used but not stored: a restart without the control plane would go by older ones")
		}
		select {
		case <-l.stop.Done():
			return // close writes what is left
		case <-time.After(wait):
		case <-l.wake:
			continue // a newer list: at once
		}
		if wait *= 2; wait > hubListRetryMax {
			wait = hubListRetryMax
		}
	}
}

// settled ends the background writes when nothing is left to write.
func (l *hubLists) settled(err error) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil || !l.settledLocked() {
		return false
	}
	l.retrying = false
	return true
}

// allStored reports whether the rows have the latest lists.
func (l *hubLists) allStored() bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.settledLocked()
}

func (l *hubLists) settledLocked() bool {
	for kind, w := range l.want {
		if l.stored[kind] != w.hash {
			return false
		}
	}
	return true
}

// load reads the stored list of kind into msg: false without an error when
// none is stored for this edge's namespace, an error when it cannot be read.
func (l *hubLists) load(kind string, msg proto.Message) (bool, error) {
	at, err := l.loadStored(kind, msg)
	return !at.IsZero(), err
}

// loadStored is load, with when the list was stored: zero when none is.
func (l *hubLists) loadStored(kind string, msg proto.Message) (time.Time, error) {
	if l == nil {
		return time.Time{}, nil
	}
	var row database.HubList
	res := l.db.Where("kind = ?", kind).Limit(1).Find(&row)
	if res.Error != nil {
		return time.Time{}, fmt.Errorf("read the stored list %q: %w", kind, res.Error)
	}
	if res.RowsAffected == 0 {
		return time.Time{}, nil
	}
	if row.Namespace != l.namespace {
		log.Warn().Str("list", kind).Str("stored_for", row.Namespace).Str("namespace", l.namespace).
			Msg("The stored list of the control plane is for another EDGE_NAMESPACE; not used")
		return time.Time{}, nil
	}
	data, err := l.sealer.aead.Open(nil, nil, row.Data, hubListAAD(&row))
	if err != nil {
		return time.Time{}, fmt.Errorf("the stored list %q does not decrypt with this ENCRYPTION_KEY (it was stored with another key, or its row was changed in the database): %w", kind, err)
	}
	if err := proto.Unmarshal(data, msg); err != nil {
		return time.Time{}, fmt.Errorf("decode the stored list %q: %w", kind, err)
	}
	l.mu.Lock()
	l.stored[kind] = row.Hash
	l.mu.Unlock()
	return row.StoredAt, nil
}

// hubListAAD binds a row's columns to its ciphertext (appliedSnapshotAAD).
func hubListAAD(row *database.HubList) []byte {
	var aad []byte
	for _, f := range []string{hubListInfo, row.Kind, row.Hash, row.Namespace, strconv.FormatInt(row.StoredAt.UTC().Unix(), 10)} {
		aad = binary.BigEndian.AppendUint64(aad, uint64(len(f)))
		aad = append(aad, f...)
	}
	return aad
}
