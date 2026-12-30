package services

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Agent Apps on the edge (TAS-84 znqr.12). The snapshot's agent Apps, with
// their status and identity bindings, are held in memory as a registry,
// installed after each apply (an edge restarted without a control plane
// applies its stored snapshot again, which installs it again).

// installedAgents is the agent registry requests are resolved with
// (agentState).
var installedAgents atomic.Pointer[agentregistry.Registry]

// agentState is what the installed registry is built from. Process-wide,
// like the registry.
//
// The control plane sends an agent App three ways, and the first that has
// it is used, App by App: with the token binding table (pushed), within
// about a second of a change; with the App itself, when this edge asked for
// it (sent), until the table lists it; in the snapshot, only with the next
// push of the configuration. So an agent just created is served, with its
// minimum assurance, and one just suspended is refused, before anybody
// pushes. An older control plane pushes only which agents are suspended
// (suspended, statusSet), which overrides the snapshot's statuses.
//
// The lists are stored too (lists), so an edge restarted without its
// control plane goes by the last ones it received, over its stored
// snapshot. When they cannot be read (unchecked), agent Apps and tokens with
// an actor are refused as Unresolved until the control plane sends one.
// known, which is stored with the Apps (apps.agent) and the token bindings,
// tells which Apps are agents all the same: one without an entry is refused
// as Unresolved, never served as an ordinary App.
//
// The control plane may push what it read a while ago, so a snapshot read
// after a list was is the newer (snapshotAfterLocked): its entries are used
// before the list's, with its bindings only, and the suspended list
// reactivates none it has suspended. That list still suspends, whatever the
// snapshot says: an agent resumed waits for the next list at worst.
//
// A control plane that does not send a list (an older one; one that has the
// namespace unlicensed) clears nothing: the last list is held (pushedHeld;
// statusSet false), as old as it was when it was read. That is stored too, so
// that a restart answers the same.
var agentState struct {
	// applyMu is held over a change to the pushed or suspended list and
	// handing it on to be stored, so that the latest is what is stored. It
	// is taken before mu.
	applyMu    sync.Mutex
	mu         sync.Mutex
	pushed     map[uint32]*pb.AgentAppConfig
	pushedHash string // tokenbinding.AgentsHash of pushed; "" when the control plane sent none
	// pushedHeld: the control plane does not send the list any more, and
	// pushed is the last one it sent.
	pushedHeld bool
	pushedAt   time.Time // when the control plane had read pushed (read_at); zero when it did not say
	sent       map[uint32]sentAgent
	sentOver   time.Time // snapshotTimeLocked when the last of sent came: the edge's clock does not compare
	snapshot   []*pb.AgentAppConfig
	snapshotAt time.Time // when the control plane began to read snapshot, like pushedAt
	// snapshotTaken is snapshotAt by the clock of the replica that took it
	// (snapshot_time), which an older control plane sends too.
	snapshotTaken time.Time
	// statusSet: the control plane sends the suspended list (when it last
	// did, after a restart). suspended is the last one either way.
	statusSet  bool
	suspended  map[uint32]bool
	statusAt   time.Time // when suspended was read, like pushedAt
	statusHash string    // tokenbinding.AgentStatusHash of the list; "" when none was sent since the start
	known      map[uint32]bool
	unchecked  bool
	// told: the control plane has sent a table, with its agents or without,
	// so what this edge holds is all it says (tellsLocked).
	told  bool
	lists *hubLists
}

// sentAgent is an agent entry that came with its App, and when.
type sentAgent struct {
	cfg *pb.AgentAppConfig
	at  time.Time
}

// sentAgentMinAge is how long an entry sent with an App outlives pushed
// lists without it: such a list may have been read before the App was an
// agent. The control plane reads a list at most 25 s before it sends it
// (grpc.tokenBindingsCacheMaxAge); a minute leaves room for the way here.
// An entry older than that is of an App the control plane has deleted, or
// moved to another namespace, since.
const sentAgentMinAge = time.Minute

// installAgentApps holds the agent Apps of a snapshot read at readAt, and
// taken by the replica's clock at taken.
func installAgentApps(cfgs []*pb.AgentAppConfig, readAt, taken time.Time) {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	agentState.snapshot, agentState.snapshotAt, agentState.snapshotTaken = cfgs, readAt, taken
	rebuildAgentsLocked()
	if agentState.pushed != nil && snapshotAfterLocked(agentState.pushedAt) {
		// The snapshot's Apps are stored by now. The flags of the list from
		// before it may have been written since, without this snapshot.
		agentState.lists.storeAgentAppFlags()
	}
}

// snapshotAfterLocked reports whether the snapshot was read after a list
// was, by the control plane's database's clock. Not when either time is
// missing: the list is used first then.
func snapshotAfterLocked(readAt time.Time) bool {
	return !readAt.IsZero() && agentState.snapshotAt.After(readAt)
}

// snapshotTimeLocked is snapshotAt or, when the control plane did not say,
// snapshotTaken.
func snapshotTimeLocked() time.Time {
	if agentState.snapshotAt.IsZero() {
		return agentState.snapshotTaken
	}
	return agentState.snapshotAt
}

// snapshotAfterAgentsLocked is snapshotAfterLocked for the agents pushed or
// sent, read at readAt. While the control plane sends no list, none comes to
// correct a wrong answer, so a snapshot without a read time is compared by
// its replica's clock: it is an older control plane's, and would otherwise
// stay behind what this edge got before for good.
func snapshotAfterAgentsLocked(readAt time.Time) bool {
	if agentState.pushed != nil && !agentState.pushedHeld {
		return snapshotAfterLocked(readAt)
	}
	return !readAt.IsZero() && snapshotTimeLocked().After(readAt)
}

// snapshotAfterSentLocked is snapshotAfterAgentsLocked for the entries sent
// with an App. Those that came while there was no snapshot are older than any
// there is.
func snapshotAfterSentLocked() bool {
	st := &agentState
	if (st.pushed == nil || st.pushedHeld) && len(st.sent) > 0 && st.sentOver.IsZero() {
		return !snapshotTimeLocked().IsZero()
	}
	return snapshotAfterAgentsLocked(st.sentOver)
}

// readAgainLocked is the time of a list that was read at readAt and is the
// one held, read at held: still held, so that it is not written again,
// unless the snapshot is newer than that.
func readAgainLocked(held, readAt time.Time) time.Time {
	if held.IsZero() || readAt.IsZero() || snapshotAfterLocked(held) {
		return readAt
	}
	return held
}

// installAgentLists holds the agent lists of a token binding message, and
// has those that changed stored in the background. All of them take effect
// at once: a suspension must not wait for the disk.
//
//   - agents: every agent this edge may serve, so an App it does not list is
//     no agent (unless it was sent since, sentAgentMinAge).
//   - suspended_agent_apps: an agent App listed is refused with
//     agent_suspended, and one not listed is served, whatever the snapshot
//     says.
//
// A full message without a list says that the control plane does not send it
// (any more): the last one is held. An agent only it has stays one, and one
// it has suspended stays so until a control plane says otherwise. A delta
// without the agents says nothing about them.
func installAgentLists(msg *pb.TokenBindingTable) {
	st := &agentState
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	st.mu.Lock()
	unchecked := st.unchecked
	st.told = st.told || msg.Full
	switch {
	case msg.AgentStatusSet:
		hash, readAt := tokenbinding.AgentStatusHash(msg.SuspendedAgentApps), readTime(msg.ReadAt)
		if st.statusSet && maps.Equal(st.suspended, idSet(msg.SuspendedAgentApps)) {
			readAt = readAgainLocked(st.statusAt, readAt)
		}
		st.statusSet, st.suspended, st.statusAt, st.statusHash = true, idSet(msg.SuspendedAgentApps), readAt, hash
	case msg.Full:
		st.statusSet, st.statusHash = false, ""
	}
	switch {
	case msg.AgentsSet:
		readAt := readTime(msg.ReadAt)
		if st.pushedHash == tokenbinding.AgentsHash(msg.Agents) {
			readAt = readAgainLocked(st.pushedAt, readAt)
		}
		holdPushedLocked(msg.Agents, readAt)
		st.unchecked = false
	case msg.Full:
		if st.unchecked && msg.AgentStatusSet {
			// All this control plane sends. An agents list that cannot be
			// read is replaced by none.
			st.unchecked = false
			log.Warn().Msg("The control plane sends no agents list, and the stored one cannot be read: agent Apps go by the stored configuration snapshot and the suspended list")
			if st.pushed == nil {
				st.pushed = map[uint32]*pb.AgentAppConfig{}
			}
		}
		st.pushedHeld, st.pushedHash = st.pushed != nil, ""
	}
	followed := st.pushedHeld && msg.AgentStatusSet
	if followed {
		st.pushed = withStatuses(st.pushed, st.suspended)
	}
	rebuildAgentsLocked()
	rows := map[string]proto.Message{}
	if st.suspended != nil && (msg.AgentStatusSet || msg.Full) {
		rows[hubListSuspendedAgents] = &pb.TokenBindingTable{SuspendedAgentApps: slices.Sorted(maps.Keys(st.suspended)), AgentStatusSet: st.statusSet, ReadAt: readAtProto(st.statusAt)}
	}
	if st.pushed != nil && (msg.AgentsSet || msg.Full || followed) {
		rows[hubListAgents] = &pb.TokenBindingTable{Agents: sortedAgents(st.pushed), AgentsSet: !st.pushedHeld, ReadAt: readAtProto(st.pushedAt)}
	}
	if unchecked && !st.unchecked {
		log.Info().Msg("The control plane has sent its agents: agent Apps and tokens are no longer refused with 503")
		// The row may be the one that could not be read.
		rows[hubListSentAgents] = sentListLocked()
	}
	// Under mu, so that an entry sent meanwhile (noteSentAgents) is not
	// replaced by the list from before it. put does not wait for the disk.
	st.lists.put(rows)
	st.mu.Unlock()
}

func idSet(ids []uint32) map[uint32]bool {
	set := make(map[uint32]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

// readAtProto is t for a stored list, unset when it is not known.
func readAtProto(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

// holdPushedLocked makes cfgs, read at readAt, the pushed list.
func holdPushedLocked(cfgs []*pb.AgentAppConfig, readAt time.Time) {
	st := &agentState
	st.pushed, st.pushedHash, st.pushedHeld = make(map[uint32]*pb.AgentAppConfig, len(cfgs)), tokenbinding.AgentsHash(cfgs), false
	st.pushedAt = readAt
	st.known = make(map[uint32]bool, len(cfgs))
	changed := false
	for _, c := range cfgs {
		if c == nil {
			continue
		}
		st.pushed[c.AppId], st.known[c.AppId] = c, true
		if _, sent := st.sent[c.AppId]; sent {
			delete(st.sent, c.AppId)
			changed = true
		}
	}
	for id, a := range st.sent {
		if time.Since(a.at) >= sentAgentMinAge {
			delete(st.sent, id)
			changed = true
			continue
		}
		st.known[id] = true
	}
	if snapshotAfterLocked(readAt) {
		for _, c := range st.snapshot {
			if c != nil {
				st.known[c.AppId] = true
			}
		}
	}
	if changed {
		storeSentLocked()
	}
}

// withStatuses is agents with the statuses of a suspended list
// (statusFrom). agents and its entries are left as they are.
func withStatuses(agents map[uint32]*pb.AgentAppConfig, suspended map[uint32]bool) map[uint32]*pb.AgentAppConfig {
	next := maps.Clone(agents)
	for id, c := range agents {
		if status := statusFrom(c.Status, suspended[id], true); status != c.Status {
			c = proto.Clone(c).(*pb.AgentAppConfig)
			c.Status = status
			next[id] = c
		}
	}
	return next
}

// statusFrom is an entry's status when the suspended list has its App
// (suspended) or, mayReactivate, does not. A revoked agent stays revoked, also
// when its App has left the list because it was deleted.
func statusFrom(status string, suspended, mayReactivate bool) string {
	switch {
	case suspended && status == models.AgentStatusActive:
		return models.AgentStatusSuspended
	case !suspended && mayReactivate && status != models.AgentStatusRevoked:
		return models.AgentStatusActive
	}
	return status
}

func sortedAgents(m map[uint32]*pb.AgentAppConfig) []*pb.AgentAppConfig {
	out := make([]*pb.AgentAppConfig, 0, len(m))
	for _, id := range slices.Sorted(maps.Keys(m)) {
		out = append(out, m[id])
	}
	return out
}

// storeSentLocked stores the entries sent with an App, in the background:
// noteSentAgents may run inside the transaction that stores the Apps, which
// stores that they are agents.
func storeSentLocked() {
	agentState.lists.put(map[string]proto.Message{hubListSentAgents: sentListLocked()})
}

// sentListLocked is the entries sent with an App, as they are stored.
func sentListLocked() *pb.TokenBindingTable {
	cfgs := make(map[uint32]*pb.AgentAppConfig, len(agentState.sent))
	for id, a := range agentState.sent {
		cfgs[id] = a.cfg
	}
	return &pb.TokenBindingTable{Agents: sortedAgents(cfgs), AgentsSet: true, ReadAt: readAtProto(agentState.sentOver)}
}

// restoreAgents starts from the lists stored in lists, which takes the
// later ones.
func restoreAgents(lists *hubLists) {
	agentState.applyMu.Lock()
	defer agentState.applyMu.Unlock()
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	st := &agentState
	st.lists, st.unchecked, st.told = lists, false, false
	var unread error
	read := func(kind string) (*pb.TokenBindingTable, time.Time) {
		msg := &pb.TokenBindingTable{}
		storedAt, err := lists.loadStored(kind, msg)
		switch {
		case err != nil:
			// Also the entries sent with an App: its own key is refused
			// without one (known), but another App's request with the agent
			// as its actor is not.
			st.unchecked = true
			unread = errors.Join(unread, err)
		case !storedAt.IsZero():
			return msg, storedAt
		}
		return nil, time.Time{}
	}
	known := st.known
	if msg, _ := read(hubListAgents); msg != nil {
		holdPushedLocked(msg.Agents, readTime(msg.ReadAt))
		if !msg.AgentsSet {
			st.pushedHeld, st.pushedHash = true, ""
		}
	}
	if msg, storedAt := read(hubListSentAgents); msg != nil {
		// None is younger than the row: a list without one that is old by
		// now drops it, as it would have without the restart.
		at := time.Now()
		if storedAt.Before(at) {
			at = storedAt
		}
		st.sent, st.sentOver = make(map[uint32]sentAgent, len(msg.Agents)), readTime(msg.ReadAt)
		for _, c := range msg.Agents {
			// The list has it, unless it is held: sent since then.
			if st.pushed[c.AppId] == nil || st.pushedHeld {
				st.sent[c.AppId] = sentAgent{cfg: c, at: at}
			}
		}
	}
	if msg, _ := read(hubListSuspendedAgents); msg != nil {
		st.statusSet, st.statusAt, st.suspended = msg.AgentStatusSet, readTime(msg.ReadAt), idSet(msg.SuspendedAgentApps)
	}
	if unread != nil {
		log.Error().Err(unread).Msg("Agent Apps, tokens with an actor, and Entra tokens without the claims that identify an agent are refused with 503 until the control plane sends its agents")
	}
	if st.known == nil {
		st.known = map[uint32]bool{}
	}
	maps.Copy(st.known, known)
	for id := range st.sent {
		st.known[id] = true
	}
	rebuildAgentsLocked()
}

// AgentsHash is the hash of the agent Apps last pushed ("" when none were),
// compared with HeartbeatResponse.agents_hash. Also "" while a newer
// snapshot with other agents is used before them: the control plane does
// not send a list again that it sent last, so when the agents are back to
// what it says, only this has the edge ask for it (znqr.346).
func AgentsHash() string {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	if snapshotAfterLocked(agentState.pushedAt) && tokenbinding.AgentsHash(agentState.snapshot) != agentState.pushedHash {
		return ""
	}
	return agentState.pushedHash
}

// noteSentAgents holds the agent entries of Apps the control plane sent on
// request (AppConfig.agent), before the Apps are stored and can be served.
func noteSentAgents(apps ...*pb.AppConfig) {
	st := &agentState
	st.mu.Lock()
	defer st.mu.Unlock()
	changed, newer := false, snapshotAfterSentLocked()
	for _, app := range apps {
		if app == nil || app.Agent == nil || st.pushed[app.Id] != nil && !st.pushedHeld {
			continue
		}
		if st.sent == nil {
			st.sent = map[uint32]sentAgent{}
		}
		if st.known == nil {
			st.known = map[uint32]bool{}
		}
		if newer {
			// sentOver is of them all: those the snapshot has too are older
			// than it.
			for _, c := range st.snapshot {
				if c != nil {
					delete(st.sent, c.AppId)
				}
			}
			st.sentOver, newer, changed = snapshotTimeLocked(), false, true
		}
		if st.sentOver.IsZero() {
			st.sentOver = snapshotTimeLocked()
		}
		changed = changed || !st.known[app.Id] || !proto.Equal(st.sent[app.Id].cfg, app.Agent)
		st.sent[app.Id], st.known[app.Id] = sentAgent{cfg: app.Agent, at: time.Now()}, true
	}
	if changed {
		storeSentLocked()
		rebuildAgentsLocked()
	}
}

// noteKnownAgents adds Apps known to be agents. reset forgets the others
// first: what this edge stored is loaded.
func noteKnownAgents(reset bool, ids ...uint32) {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	changed := reset
	if reset || agentState.known == nil {
		agentState.known = map[uint32]bool{}
	}
	for _, id := range ids {
		if !agentState.known[id] {
			agentState.known[id] = true
			changed = true
		}
	}
	if changed {
		rebuildAgentsLocked()
	}
}

// loadAgentFlags lists the Apps stored as agents (database.App.Agent).
func loadAgentFlags(db *gorm.DB) ([]uint32, error) {
	var ids []uint32
	err := db.Unscoped().Model(&database.App{}).Where("agent = ?", true).Pluck("id", &ids).Error
	return ids, err
}

// storeAgentAppFlags has the stored Apps' agent flags written.
func (l *hubLists) storeAgentAppFlags() {
	if l == nil {
		return
	}
	l.store("which Apps are agents", func(ctx context.Context) error { return storeAgentAppFlags(l.db.WithContext(ctx)) })
}

// storeAgentAppFlags makes the stored Apps' agent flags those of known, the
// agents a pushed list left (installAgentLists). Apps stored later bring
// their own. With nothing to change it writes nothing.
func storeAgentAppFlags(db *gorm.DB) error {
	promoted, demoted, err := agentAppFlagChanges(db)
	if err != nil || len(promoted)+len(demoted) == 0 {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		promoted, demoted, err := agentAppFlagChanges(tx)
		if err != nil {
			return err
		}
		if err := setAgentAppFlags(tx, promoted, true); err != nil {
			return err
		}
		return setAgentAppFlags(tx, demoted, false)
	})
}

// agentAppFlagChanges lists the Apps known to be agents but not stored as
// one, and those stored as one but not known. An agent known whose App is not
// stored (one of no use to this edge, or not synced yet) is not listed.
func agentAppFlagChanges(db *gorm.DB) (promoted, demoted []uint32, err error) {
	stored, err := loadAgentFlags(db)
	if err != nil {
		return nil, nil, err
	}
	// Read after the flags: an App is noted before it is stored, so one
	// stored meanwhile is not taken for one the list dropped.
	agentState.mu.Lock()
	known := maps.Clone(agentState.known)
	if known == nil {
		known = map[uint32]bool{}
	}
	if snapshotAfterLocked(agentState.pushedAt) {
		for _, c := range agentState.snapshot {
			if c != nil {
				known[c.AppId] = true
			}
		}
	}
	agentState.mu.Unlock()
	for _, id := range stored {
		if !known[id] {
			demoted = append(demoted, id)
		}
	}
	for some := range slices.Chunk(slices.Sorted(maps.Keys(known)), agentFlagBatch) {
		var ids []uint32
		if err := db.Unscoped().Model(&database.App{}).Where("id IN ? AND agent <> ?", some, true).Pluck("id", &ids).Error; err != nil {
			return nil, nil, err
		}
		promoted = append(promoted, ids...)
	}
	return promoted, demoted, nil
}

// setAgentAppFlags sets the agent flag of the stored Apps of ids.
func setAgentAppFlags(tx *gorm.DB, ids []uint32, agent bool) error {
	for start := 0; start < len(ids); start += agentFlagBatch {
		end := min(start+agentFlagBatch, len(ids))
		// Read first: an UPDATE of no rows drops every configuration cache too.
		var differ []uint32
		if err := tx.Unscoped().Model(&database.App{}).Where("id IN ? AND agent <> ?", ids[start:end], agent).
			Pluck("id", &differ).Error; err != nil {
			return err
		}
		if len(differ) == 0 {
			continue
		}
		// UpdateColumn: updated_at is what the credential sync compares.
		if err := tx.Unscoped().Model(&database.App{}).Where("id IN ?", differ).UpdateColumn("agent", agent).Error; err != nil {
			return err
		}
	}
	return nil
}

// ForgetAgents drops every agent held in memory, as the end of the process
// does, once their lists are stored (hubLists.close). For tests, whose
// processes serve as several edges.
func ForgetAgents() {
	st := &agentState
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	st.mu.Lock()
	lists := st.lists
	st.mu.Unlock()
	lists.close() // reads st.known
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pushed, st.pushedHash, st.pushedHeld, st.pushedAt = nil, "", false, time.Time{}
	st.sent, st.sentOver, st.snapshot, st.snapshotAt, st.snapshotTaken = nil, time.Time{}, nil, time.Time{}, time.Time{}
	st.statusSet, st.suspended, st.statusAt, st.statusHash = false, nil, time.Time{}, ""
	st.known, st.unchecked, st.told, st.lists = nil, false, false, nil
	rebuildAgentsLocked()
}

// AgentStatusHash is the hash of the suspended agent list held ("" when
// none is), compared with HeartbeatResponse.agent_status_hash. Also "" while
// a newer snapshot has others suspended, as in AgentsHash.
func AgentStatusHash() string {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	if snapshotAfterLocked(agentState.statusAt) {
		var suspended []uint32
		for _, c := range agentState.snapshot {
			if c != nil && c.Status != models.AgentStatusActive {
				suspended = append(suspended, c.AppId)
			}
		}
		if tokenbinding.AgentStatusHash(suspended) != agentState.statusHash {
			return ""
		}
	}
	return agentState.statusHash
}

// tellsLocked reports whether the control plane has ever told this edge its
// agents. Its first table does, also without agents, and so do the lists
// stored from it. A control plane that sends no lists leaves nothing stored:
// after a restart, the edge waits for its first table again.
func tellsLocked() bool {
	return agentState.told || agentState.pushed != nil || agentState.suspended != nil
}

// rebuildAgentsLocked installs the registry of agentState.
func rebuildAgentsLocked() {
	st := &agentState
	out := make([]*pb.AgentAppConfig, 0, len(st.pushed)+len(st.sent)+len(st.snapshot))
	listed := map[uint32]bool{}
	type binding struct {
		kind, tenant, value string
		issuer              uint32
	}
	claimed := map[binding]bool{}
	key := func(b *pb.AgentBindingConfig) binding { return binding{b.Kind, b.TenantId, b.Value, b.IssuerId} }
	inSnapshot := make(map[uint32]*pb.AgentAppConfig, len(st.snapshot))
	for _, c := range st.snapshot {
		if c != nil {
			inSnapshot[c.AppId] = c
		}
	}
	// A newer snapshot's entries come first, with their bindings.
	newer := snapshotAfterAgentsLocked(st.pushedAt)
	if newer {
		for _, c := range inSnapshot {
			for _, b := range c.Bindings {
				if b != nil {
					claimed[key(b)] = true
				}
			}
		}
	}
	// An App sent since the list is newer than the entry of a held one, and
	// older than a snapshot after it.
	sent := maps.Clone(st.sent)
	if (st.pushed == nil || st.pushedHeld) && snapshotAfterSentLocked() {
		maps.DeleteFunc(sent, func(id uint32, _ sentAgent) bool { return inSnapshot[id] != nil })
	}
	for id, c := range st.pushed {
		if newer {
			if inSnapshot[id] != nil {
				continue // added below
			}
			c = proto.Clone(c).(*pb.AgentAppConfig)
			c.Bindings = slices.DeleteFunc(c.Bindings, func(b *pb.AgentBindingConfig) bool { return b == nil || claimed[key(b)] })
		}
		if e := sent[id].cfg; e != nil { // only while the list is held
			c = proto.Clone(c).(*pb.AgentAppConfig)
			c.Status, c.MinAssurance, c.AgentType, c.Name = e.Status, e.MinAssurance, e.AgentType, e.Name
			c.MayAssertSubject, c.AssertSubjectPattern = e.MayAssertSubject, e.AssertSubjectPattern
		}
		if st.suspended[id] && c.Status == models.AgentStatusActive {
			// The suspended list is newer when it came without the agents
			// (to a namespace no longer licensed). It suspends a pushed
			// entry and never reactivates one.
			c = proto.Clone(c).(*pb.AgentAppConfig)
			c.Status = models.AgentStatusSuspended
		}
		listed[id] = true
		for _, b := range c.Bindings {
			if b != nil {
				claimed[key(b)] = true
			}
		}
		out = append(out, c)
	}
	reactivates := st.statusSet && !snapshotAfterLocked(st.statusAt)
	// An entry that is not pushed: with the suspended list's status, and
	// without the bindings a pushed agent has (one moved between agents).
	add := func(c *pb.AgentAppConfig, bindings []*pb.AgentBindingConfig, mayReactivate bool) {
		listed[c.AppId] = true
		e := &pb.AgentAppConfig{AppId: c.AppId, AgentType: c.AgentType, Status: statusFrom(c.Status, st.suspended[c.AppId], reactivates && mayReactivate), MinAssurance: c.MinAssurance, Name: c.Name,
			MayAssertSubject: c.MayAssertSubject, AssertSubjectPattern: c.AssertSubjectPattern}
		for _, b := range bindings {
			if b != nil && (newer || !claimed[key(b)]) {
				e.Bindings = append(e.Bindings, b)
			}
		}
		out = append(out, e)
	}
	for id, a := range sent {
		if c := a.cfg; !listed[id] {
			// Sent without its bindings. Newer than the suspended list, so
			// a suspension it carries stands.
			add(c, inSnapshot[id].GetBindings(), false)
		}
	}
	for _, c := range st.snapshot {
		if c != nil && !listed[c.AppId] {
			add(c, c.Bindings, true)
		}
	}
	build := agentregistry.NewKnowing
	switch {
	case st.unchecked:
		build = agentregistry.NewUnchecked
	case !tellsLocked():
		build = agentregistry.NewUntold
	}
	installedAgents.Store(build(out, st.known))
}

// storeAgentAppsActive undoes, for the edge's own store, the hub's
// mixed-version projection: a suspended or revoked agent App arrives
// inactive, so that edges without an agent registry refuse it. Only an App
// the hub holds active is in the snapshot, so an agent App listed in
// agent_apps is stored active, and this edge refuses it from the registry
// with agent_suspended rather than as an inactive App. config may be the
// snapshot as received, which is stored as it is: a snapshot that needs a
// change is copied first.
func storeAgentAppsActive(config *pb.ConfigurationSnapshot) *pb.ConfigurationSnapshot {
	listed := map[uint32]bool{}
	for _, a := range config.AgentApps {
		if a != nil {
			listed[a.AppId] = true
		}
	}
	var out *pb.ConfigurationSnapshot
	for i, app := range config.Apps {
		if app == nil || app.IsActive || !listed[app.Id] {
			continue
		}
		if out == nil {
			out = proto.Clone(config).(*pb.ConfigurationSnapshot)
		}
		out.Apps[i].IsActive = true
	}
	if out == nil {
		return config
	}
	return out
}

// InstalledAgents returns the agent registry (agentState): empty before the
// control plane sent an agent.
func InstalledAgents() *agentregistry.Registry {
	if r := installedAgents.Load(); r != nil {
		return r
	}
	return agentregistry.NewUntold(nil, nil)
}

// agentSuspended is the refusal (403 agent_suspended, contract section 5)
// for a credential of a suspended or revoked agent App (TAS-84 znqr.135).
func agentSuspended(appID uint) *authidentity.Error {
	detail := agentregistry.ReasonAgentSuspended
	if appID != 0 {
		detail += ": app " + strconv.FormatUint(uint64(appID), 10)
	}
	return authidentity.NewError(authidentity.ErrAgentSuspended, detail).ForApp(appID)
}

// suspendedAgentApp is the refusal for a credential of appID when the
// installed registry holds appID as a suspended or revoked agent App, or
// nil. A registry that has not caught up yet leaves the credential to the
// other checks, which refuse it too (the hub sends such an App inactive and
// marks its token client off in the binding table).
func suspendedAgentApp(appID uint) *authidentity.Error {
	if a := InstalledAgents().Agent(appID); a != nil && !a.Usable() {
		return agentSuspended(appID)
	}
	return nil
}

// TokenIssuer returns the id and URL of the installed token issuer slug
// names (0 and "" when none is).
func TokenIssuer(slug string) (id uint, url string) {
	snap := installedTokenAuth.Load()
	if snap == nil || slug == "" {
		return 0, ""
	}
	for _, is := range snap.issuers {
		if is.Slug == slug {
			return uint(is.Id), is.IssuerUrl
		}
	}
	return 0, ""
}
