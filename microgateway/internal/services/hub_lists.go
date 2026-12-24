package services

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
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
// row ends up the same; one that is behind replaces a newer list until it
// receives that list itself or, if it stops before that, until another
// process receives a list that is not the one it stored last.
//
// What the same messages say that has tables of its own (the token binding
// table, the token user links, which Apps are agents) is stored the same
// way, by functions that write what is current when they run (write). Of the
// first two only the rows that change are written. After a delta these are
// told from what this process stored last, so a row that another process
// wrote and did not live to change stays. A full table, whether or not it is
// the one held, is compared with the rows themselves and corrects such a row,
// unless it is written between that comparison and the write that follows:
// then the next full table does. One comes at every connect, and when a delta
// or the hashes of a heartbeat are not of what this process holds.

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
	// hubTableWriteTimeout ends a write of a table, which can be large. At
	// the stop of the edge, one in progress has hubTableFinishTimeout left,
	// and the last ones of what is not stored yet hubTableStopTimeout.
	hubTableWriteTimeout  = 30 * time.Second
	hubTableFinishTimeout = 10 * time.Second
	hubTableStopTimeout   = 5 * time.Second
)

// hubListRetryMin is a variable for tests, read when a store is made.
var hubListRetryMin = time.Second

// hubLists stores the lists of one database.
type hubLists struct {
	db *gorm.DB
	// sealer is nil on a database without a snapshot store, whose lists are
	// neither stored nor loaded; its tables are.
	sealer *snapshotSealer
	// namespace is the edge's: a row of another one counts as none.
	namespace string
	// stop ends the background writes after the one in progress, which
	// writes ends.
	stop, writes             context.Context
	cancelStop, cancelWrites context.CancelFunc

	// writeMu is held over a write, mu over the maps only.
	writeMu sync.Mutex
	mu      sync.Mutex
	// want is the latest list of each kind, stored the hash of the row.
	want     map[string]wantedList
	stored   map[string]string
	tables   []*hubTable           // in the order of their first store
	last     func(context.Context) // whenStored
	retrying bool                  // the background writer runs
	writer   sync.WaitGroup        // it, so that close can wait for its end
	closing  sync.Once
	closed   bool          // the last write is over: nothing is written any more
	wake     chan struct{} // ends the wait between background writes
	retryMin time.Duration
}

// hubTable is what a table is stored with.
type hubTable struct {
	name  string
	write func(context.Context) error
	// asked counts the calls of store, done is asked as of the last write.
	asked, done uint64
}

type wantedList struct {
	data []byte
	hash string
}

func newHubLists(db *gorm.DB, namespace string) *hubLists {
	sealer, _ := sealerOf(db, "the lists of the control plane (suspended agents)")
	l := &hubLists{db: db, sealer: sealer, namespace: namespace, want: map[string]wantedList{}, stored: map[string]string{}, wake: make(chan struct{}, 1), retryMin: hubListRetryMin}
	l.stop, l.cancelStop = context.WithCancel(context.Background())
	l.writes, l.cancelWrites = context.WithCancel(context.Background())
	return l
}

// close ends the background writes, after a last one of what is not stored
// yet, so that an edge that is stopped starts again from the latest lists.
// Nothing is written once it has returned: what comes later is used but not
// stored, which the log says.
func (l *hubLists) close() {
	if l == nil {
		return
	}
	l.closing.Do(func() {
		l.mu.Lock() // no writer is started from here on
		l.cancelStop()
		l.mu.Unlock()
		// Waits for a write in progress, which may be of an older list. It is not
		// cancelled at once: what it writes would then have to be written again.
		finish := time.AfterFunc(hubTableFinishTimeout, l.cancelWrites)
		defer finish.Stop()
		l.writer.Wait()
		err := l.flush(context.Background(), hubTableStopTimeout)
		l.mu.Lock()
		defer l.mu.Unlock()
		l.closed = true
		if err != nil {
			log.Error().Err(err).Msg(notStoredAtStop)
		} else if !l.settledLocked() || l.last != nil {
			l.dropLocked()
		}
	})
}

const notStoredAtStop = "The control plane's latest lists are not stored: a start without the control plane goes by older ones"

// dropLocked is for what comes too late for the last write.
func (l *hubLists) dropLocked() {
	l.last = nil
	log.Warn().Str("reason", "they came while the edge was stopping").Msg(notStoredAtStop)
}

// startWriterLocked has the background writer run, unless l is being closed:
// then close does the last write.
func (l *hubLists) startWriterLocked() {
	switch {
	case l.closed:
		l.dropLocked()
	case l.stop.Err() == nil && !l.retrying:
		l.retrying = true
		l.writer.Add(1)
		go func() {
			defer l.writer.Done()
			l.write()
		}()
	}
}

// put has the latest lists stored, by kind, unless the rows have them
// already. It never waits for the database: a locked or slow one must hold
// up neither a request nor the control plane's next message. A list that
// cannot be stored is written again until it is.
func (l *hubLists) put(lists map[string]proto.Message) {
	if l == nil || l.sealer == nil {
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
	l.startLocked(changed)
}

// store has a table written by write, which stores what is current when it
// runs, in the background and again until it succeeds. Like put, it never
// waits for the database.
func (l *hubLists) store(name string, write func(context.Context) error) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	i := slices.IndexFunc(l.tables, func(t *hubTable) bool { return t.name == name })
	if i < 0 {
		i = len(l.tables)
		l.tables = append(l.tables, &hubTable{name: name})
	}
	l.tables[i].write = write
	l.tables[i].asked++
	l.startLocked(true)
}

// whenStored has write run once in the background, after what is not stored
// yet, and what comes until it runs. If some of that cannot be stored, write
// is dropped, as is one that another call replaces; at the stop it is kept for
// the last write (close).
func (l *hubLists) whenStored(write func(context.Context)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.last = write
	l.startWriterLocked()
}

// startLocked has what is not stored written; changed: there is something
// newer than what a write that failed was about, so it is tried at once.
func (l *hubLists) startLocked(changed bool) {
	switch {
	case l.settledLocked():
	case !l.retrying:
		l.startWriterLocked()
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

// flush writes the lists whose row is not the latest, then the tables, and
// when all of it is stored what whenStored was given; when something newer
// has come meanwhile, the next flush does. Writes are one at a time and each
// takes the latest list, so an older one never replaces it. A table's write
// ends with tables or after tableTimeout.
func (l *hubLists) flush(tables context.Context, tableTimeout time.Duration) error {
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
	failed = errors.Join(failed, l.flushTables(tables, tableTimeout))
	l.mu.Lock()
	var last func(context.Context)
	// At the stop, what this write could not store the one of close does.
	if settled := l.settledLocked(); settled || (failed != nil && l.stop.Err() == nil) {
		if settled {
			last = l.last
		}
		l.last = nil
	}
	l.mu.Unlock()
	if last != nil {
		ctx, cancel := context.WithTimeout(context.Background(), hubListWriteTimeout)
		defer cancel()
		last(ctx)
	}
	return failed
}

// flushTables writes the tables with something new. Under writeMu.
func (l *hubLists) flushTables(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	l.mu.Lock()
	tables := slices.Clone(l.tables)
	l.mu.Unlock()
	var failed error
	for _, t := range tables {
		l.mu.Lock()
		asked, write := t.asked, t.write
		done := t.done == asked
		l.mu.Unlock()
		if done {
			continue
		}
		if err := database.NoteWrite(database.WriteConfiguration, write(ctx)); err != nil {
			failed = errors.Join(failed, fmt.Errorf("store %s: %w", t.name, err))
			continue
		}
		l.mu.Lock()
		t.done = asked
		l.mu.Unlock()
	}
	return failed
}

// write writes until every row is the latest, or l is closed.
func (l *hubLists) write() {
	wait := l.retryMin
	for l.stop.Err() == nil { // after that, close writes what is left
		err := l.flush(l.writes, hubTableWriteTimeout)
		if l.settled(err) {
			return
		}
		if err == nil || l.stop.Err() != nil {
			continue // a newer list came meanwhile, or the stop
		}
		log.Error().Err(err).Dur("retry_in", wait).Msg("The control plane's latest lists are used but not stored: a restart without the control plane would go by older ones")
		select {
		case <-l.stop.Done():
			continue
		case <-time.After(wait):
		case <-l.wake:
			continue // a newer list: at once
		}
		if wait *= 2; wait > hubListRetryMax {
			wait = hubListRetryMax
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.retrying = false
}

// settled ends the background writes when nothing is left to write.
func (l *hubLists) settled(err error) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil || l.last != nil || !l.settledLocked() {
		return false
	}
	l.retrying = false
	return true
}

// settledLocked reports whether the database has the latest lists and tables.
func (l *hubLists) settledLocked() bool {
	for kind, w := range l.want {
		if l.stored[kind] != w.hash {
			return false
		}
	}
	for _, t := range l.tables {
		if t.done != t.asked {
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
	if l == nil || l.sealer == nil {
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
