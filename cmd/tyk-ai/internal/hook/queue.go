package hook

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/userdir"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// Decision is a decision as Studio takes it (toolrules.Decision). It has no
// command, path or argument.
type Decision struct {
	ID          string    `json:"id"`
	DecidedAt   time.Time `json:"decided_at"`
	SessionID   string    `json:"session_id,omitempty"`
	ToolCallID  string    `json:"tool_call_id,omitempty"`
	TurnID      string    `json:"turn_id,omitempty"`
	ToolKind    string    `json:"tool_kind"`
	MCPServer   string    `json:"mcp_server,omitempty"`
	Tool        string    `json:"tool,omitempty"`
	PackID      string    `json:"pack_id,omitempty"`
	PackVersion string    `json:"pack_version,omitempty"`
	RuleID      string    `json:"rule_id,omitempty"`
	Outcome     string    `json:"outcome,omitempty"`
	Mode        string    `json:"mode,omitempty"`
	Gap         string    `json:"gap,omitempty"`

	// call tells two events for one call of a tool, which Claude Code sends
	// sometimes. It stays on the machine.
	call string
}

// queued is a line of the queue.
type queued struct {
	Decision
	Call string `json:"call,omitempty"`
	// User is whose it is (Queue.tag), "" if nobody was signed in.
	User string `json:"user,omitempty"`
}

func randomID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// The ids that Studio stores (toolrules.OptionalID). It would leave out any
// other, but a long one could make the upload too large.
var (
	toolCallPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,255}$`)
	turnPattern     = regexp.MustCompile(`^[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}$`)
)

// fitting is id if it matches pattern, and "" otherwise.
func fitting(id string, pattern *regexp.Regexp) string {
	if !pattern.MatchString(id) {
		return ""
	}
	return id
}

func callKey(e *Event) string {
	if e.Session == "" || e.ToolUse == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(e.Session + "\x00" + e.ToolUse))
	return hex.EncodeToString(sum[:12])
}

const (
	// queueLimit is the most bytes in the queue: several thousand decisions.
	// The same can be on its way to Studio.
	queueLimit = 4 << 20
	// queueKeep is how much is kept when it is full, so that it is not
	// rewritten for each decision after that.
	queueKeep = queueLimit * 3 / 4
	// repeatTime is how long sent.json remembers a call.
	repeatTime = 10 * time.Minute
)

// Queue is the decisions that Studio does not have yet, in the directory of a
// Cache:
//
//	queue.jsonl    new ones, appended by any number of hooks
//	sending.jsonl  those that Send works on, which only it changes
//	sent.json      the calls of the last ones sent
//	dropped.json   how many did not fit, by user, and dropping.json, what Studio is told
type Queue struct {
	Dir string
	// Login and User are the IDs of the sign-in there is now and of its user
	// (login.Manager.LoginUser), "" if there is none. What is added is the user's.
	// Sent is what is theirs, and what was made without a sign-in. The rest waits
	// for its user, as long as there is room.
	Login, User string
	limit       int64 // 0 is queueLimit
}

func (q Queue) path(name string) string { return filepath.Join(q.Dir, name) }

var errBusy = errors.New("the queue is in use")

// lock takes a lock file, and tries until ctx ends.
func (q Queue) lock(ctx context.Context, name string) (unlock func(), err error) {
	if err := userdir.MakeDir(q.Dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(q.path(name), os.O_CREATE|os.O_RDWR, 0o600) // never deleted
	if err != nil {
		return nil, err
	}
	for {
		ok, err := userdir.TryLock(f)
		if ok {
			return func() { _ = f.Close() }, nil
		}
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, errBusy
		case <-time.After(2 * time.Millisecond):
		}
	}
}

// Add appends d.
func (q Queue) Add(ctx context.Context, d *Decision) error {
	line, err := json.Marshal(queued{*d, d.call, q.tag()})
	if err != nil {
		return err
	}
	unlock, err := q.lock(ctx, "queue.lock")
	if err != nil {
		return err
	}
	defer unlock()
	limit := q.limit
	if limit == 0 {
		limit = queueLimit
	}
	size := int64(0)
	if info, err := os.Stat(q.path("queue.jsonl")); err == nil {
		size = info.Size()
	}
	if size+int64(len(line))+2 > limit {
		if err := q.shrink(limit * 3 / 4); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(q.path("queue.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// The line break comes first too: a process that was killed may have left
	// half a line.
	_, err = f.Write(append(append([]byte{'\n'}, line...), '\n'))
	return errors.Join(err, f.Close())
}

// worth is how much a decision is kept when there is no room: first the calls
// without a rule go, then the allowed ones, then the rest, oldest first.
func (d Decision) worth() int {
	switch {
	case d.Gap != "" || d.Outcome != "" && d.Outcome != string(toolrule.Allow):
		return 2
	case d.Outcome != "":
		return 1
	}
	return 0
}

// shrink drops decisions until at most keep bytes are left.
func (q Queue) shrink(keep int64) error {
	all, err := readQueue(q.path("queue.jsonl"))
	if err != nil {
		return err
	}
	lines, size := make([][]byte, len(all)), int64(0)
	for i, d := range all {
		if lines[i], err = json.Marshal(d); err != nil {
			return err
		}
		size += int64(len(lines[i])) + 2
	}
	dropped := map[string]int{}
	for worth := 0; worth <= 2 && size > keep; worth++ {
		for i, d := range all {
			if size > keep && lines[i] != nil && d.worth() == worth {
				size -= int64(len(lines[i])) + 2
				lines[i] = nil
				dropped[d.User]++
			}
		}
	}
	var out bytes.Buffer
	for _, line := range lines {
		if line != nil {
			out.WriteByte('\n')
			out.Write(line)
			out.WriteByte('\n')
		}
	}
	// Counted first: too many is better than none.
	if err := q.drop(dropped); err != nil {
		return err
	}
	return userdir.WriteFile(q.path("queue.jsonl"), out.Bytes())
}

// Dropped is how many decisions did not fit, for Studio to be told once.
type Dropped struct {
	ID    string `json:"id"`
	Count int    `json:"count"`
}

// dropped are the numbers in a file, by user.
func (q Queue) dropped(file string) map[string]Dropped { return readMap[Dropped](q.path(file)) }

func readMap[V any](path string) map[string]V {
	var out map[string]V
	raw, err := userdir.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &out) != nil || out == nil {
		return map[string]V{}
	}
	return out
}

func writeMap[V any](path string, m map[string]V) error {
	if len(m) == 0 {
		return userdir.Remove(path)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return userdir.WriteFile(path, raw)
}

// ours reports whether what was left with a tag is for this login to send.
func (q Queue) ours(tag string) bool {
	return tag == "" || tag == q.Login || tag == q.User
}

// tag is what is kept with what this login leaves: its user, or itself when Studio
// did not say who that is.
func (q Queue) tag() string { return cmp.Or(q.User, q.Login) }

// split parts what this login sends from the rest. What was made without a login
// is its from then on.
func (q Queue) split(all []queued) (ours, others []queued) {
	for _, d := range all {
		if !q.ours(d.User) {
			others = append(others, d)
			continue
		}
		d.User = cmp.Or(d.User, q.tag())
		ours = append(ours, d)
	}
	return ours, others
}

// SendDropped gives the number of decisions that did not fit to send, if there
// are any: the same number with the same id until send returns nil.
func (q Queue) SendDropped(ctx context.Context, send func(context.Context, Dropped) error) error {
	unlock, err := q.onlySender(ctx)
	if unlock == nil {
		return err
	}
	defer unlock()
	telling := q.dropped("dropping.json")
	if err := q.takeDropped(ctx, telling); err != nil {
		return err
	}
	for user, d := range telling {
		if !q.ours(user) {
			continue
		}
		if err := send(ctx, d); err != nil {
			return err
		}
		delete(telling, user)
		if err := writeMap(q.path("dropping.json"), telling); err != nil {
			return err
		}
	}
	return nil
}

// takeDropped moves the numbers that this login sends to telling, except where one
// is still on its way.
func (q Queue) takeDropped(ctx context.Context, telling map[string]Dropped) error {
	unlock, err := q.lock(ctx, "queue.lock")
	if err != nil {
		return err
	}
	defer unlock()
	waiting, moved := q.dropped("dropped.json"), false
	for user, d := range waiting {
		to := cmp.Or(user, q.tag())
		if _, ok := telling[to]; !ok && q.ours(user) {
			telling[to], moved = d, true
			delete(waiting, user)
		}
	}
	if !moved {
		return nil
	}
	if err := writeMap(q.path("dropping.json"), telling); err != nil {
		return err
	}
	return writeMap(q.path("dropped.json"), waiting)
}

// drop counts decisions that did not fit, by user.
func (q Queue) drop(more map[string]int) error {
	if len(more) == 0 {
		return nil
	}
	all := q.dropped("dropped.json")
	for user, n := range more {
		d := all[user]
		all[user] = Dropped{ID: cmp.Or(d.ID, randomID()), Count: d.Count + n}
	}
	return writeMap(q.path("dropped.json"), all)
}

// readQueue reads a file of decisions, without the lines that are damaged.
func readQueue(path string) ([]queued, error) {
	raw, err := userdir.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []queued
	lines := bufio.NewScanner(bytes.NewReader(raw))
	lines.Buffer(nil, len(raw)+1)
	for lines.Scan() {
		var d queued
		if json.Unmarshal(lines.Bytes(), &d) == nil && d.ID != "" {
			out = append(out, d)
		}
	}
	return out, lines.Err()
}

func writeQueue(path string, all []queued) error {
	if len(all) == 0 {
		return userdir.Remove(path)
	}
	var out bytes.Buffer
	for _, d := range all {
		line, err := json.Marshal(d)
		if err != nil {
			return err
		}
		out.Write(append(line, '\n'))
	}
	return userdir.WriteFile(path, out.Bytes())
}

// MaxBatch is how many decisions Studio takes at a time (toolrules.MaxBatch).
const MaxBatch = 500

// ErrRefused: Studio will never take this batch.
var ErrRefused = errors.New("AI Studio refuses the decisions")

// ErrTooLarge: the batch does not get to Studio, but a smaller one may.
var ErrTooLarge = errors.New("the decisions did not get to AI Studio")

// ErrGivenUp: some decisions are lost, and the others were sent.
var ErrGivenUp = errors.New("decisions are given up")

// Send gives all decisions to send, in batches. A batch stays here until send
// returns nil, and is then sent again with the same ids, which Studio stores
// once. Of a batch that Studio refuses, only the decisions that it refuses on
// their own are given up. One that is too large on its own is given up, and counted
// as dropped, only if another one gets through after that: else nothing may. Only
// one process sends at a time: for another one, Send does nothing.
func (q Queue) Send(ctx context.Context, send func(context.Context, []Decision) error) (err error) {
	unlock, err := q.onlySender(ctx)
	if unlock == nil {
		return err
	}
	defer unlock()
	lost := 0
	defer func() {
		switch {
		case lost == 0:
		case err == nil:
			err = fmt.Errorf("%w: %d, which are too large for something in front of AI Studio", ErrGivenUp, lost)
		default: // it is not ErrGivenUp, since the others were not all sent
			err = fmt.Errorf("%w (and %d given up, which are too large for something in front of AI Studio)", err, lost)
		}
	}()
	// An upload has half of what was refused, and twice what got through, but not
	// again as much as was refused.
	size, most := MaxBatch, MaxBatch
	for {
		batch, last, err := q.next(ctx)
		if err != nil {
			return err
		}
		for len(batch) > 0 {
			n := min(len(batch), size)
			err := sendAll(ctx, batch[:n], send)
			refused, tooLarge := errors.Is(err, ErrRefused), errors.Is(err, ErrTooLarge)
			switch {
			case err == nil:
				if err := q.sent(batch[:n]); err != nil {
					return err
				}
				size = min(2*n, most)
			case !refused && !tooLarge:
				return err
			case n > 1:
				size, most = n/2, n-1
				continue
			case tooLarge:
				if batch, err = q.passOver(ctx, batch, send, err); err != nil {
					return err
				}
				lost++
				fallthrough
			default:
				size, most = MaxBatch, MaxBatch
			}
			batch = batch[n:]
			if err := writeQueue(q.path("sending.jsonl"), batch); err != nil {
				return err
			}
		}
		if last {
			return nil
		}
	}
}

// passOver counts the first decision of batch as dropped, which is too large on its
// own, if the smallest other one gets through. Else it returns tooLarge. The batch
// it returns is without that other one.
func (q Queue) passOver(ctx context.Context, batch []queued, send func(context.Context, []Decision) error, tooLarge error) ([]queued, error) {
	i := smallest(batch[1:]) + 1
	if i == 0 {
		return nil, tooLarge
	}
	other := batch[i : i+1]
	if err := sendAll(ctx, other, send); err == nil {
		if err := q.sent(other); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, ErrRefused) { // which is Studio's answer
		return nil, tooLarge
	}
	batch = slices.Delete(batch, i, i+1)
	if err := writeQueue(q.path("sending.jsonl"), batch); err != nil {
		return nil, err
	}
	unlock, err := q.lock(ctx, "queue.lock") // hooks count too
	if err != nil {
		return nil, err
	}
	defer unlock()
	return batch, q.drop(map[string]int{batch[0].User: 1})
}

func sendAll(ctx context.Context, batch []queued, send func(context.Context, []Decision) error) error {
	out := make([]Decision, len(batch))
	for i, d := range batch {
		out[i] = d.Decision
	}
	return send(ctx, out)
}

// smallest is the index of the decision that is the shortest to send, -1 if there is
// none.
func smallest(batch []queued) int {
	at, least := -1, 0
	for i, d := range batch {
		if raw, err := json.Marshal(d.Decision); err == nil && (at < 0 || len(raw) < least) {
			at, least = i, len(raw)
		}
	}
	return at
}

// Alone runs f if no other process of the user does with the same file in dir,
// and reports whether it did.
func Alone(ctx context.Context, dir, file string, f func() error) (bool, error) {
	unlock, err := Queue{Dir: dir}.only(ctx, file)
	if unlock == nil {
		return false, err
	}
	defer unlock()
	return true, f()
}

// onlySender takes the lock for sending, nil if another process has it.
func (q Queue) onlySender(ctx context.Context) (unlock func(), err error) {
	return q.only(ctx, "sending.lock")
}

func (q Queue) only(ctx context.Context, file string) (unlock func(), err error) {
	now, cancel := context.WithCancel(ctx)
	cancel()
	unlock, err = q.lock(now, file)
	if errors.Is(err, errBusy) {
		return nil, nil
	}
	return unlock, err
}

// next returns what is to be sent now: the rest of the last time, and what is in
// the queue if that is not much, so that one which does not get through has others
// with it. The calls that are in it twice are left out. It is the last if it
// has all of a queue that is not a backlog: what comes meanwhile waits for the
// next time, so that it is not sent one by one.
func (q Queue) next(ctx context.Context) (batch []queued, last bool, err error) {
	rest, err := readQueue(q.path("sending.jsonl"))
	if err != nil {
		return nil, false, err
	}
	rest, others := q.split(rest)
	if len(others) > 0 { // of a user whose upload did not end
		if err := q.putBack(ctx, others, rest); err != nil {
			return nil, false, err
		}
	}
	if rest = q.unique(rest); len(rest) >= MaxBatch {
		return rest, false, nil
	}
	unlock, err := q.lock(ctx, "queue.lock")
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	all, err := readQueue(q.path("queue.jsonl"))
	if err != nil {
		return nil, true, err
	}
	all, others = q.split(all)
	if len(all) == 0 {
		return rest, true, nil
	}
	last = len(all) < MaxBatch
	there := map[string]bool{} // in both files
	for _, d := range rest {
		there[d.ID] = true
	}
	all = append(rest, slices.DeleteFunc(all, func(d queued) bool { return there[d.ID] })...)
	if err := writeQueue(q.path("sending.jsonl"), all); err != nil {
		return nil, false, err
	}
	// If this fails, the decisions are in both files, and Studio stores them
	// once.
	if err := writeQueue(q.path("queue.jsonl"), others); err != nil {
		return nil, false, err
	}
	return q.unique(all), last, nil
}

// putBack moves others from sending.jsonl to the front of the queue, and leaves rest.
func (q Queue) putBack(ctx context.Context, others, rest []queued) error {
	unlock, err := q.lock(ctx, "queue.lock")
	if err != nil {
		return err
	}
	defer unlock()
	all, err := readQueue(q.path("queue.jsonl"))
	if err != nil {
		return err
	}
	if err := writeQueue(q.path("queue.jsonl"), append(others, all...)); err != nil {
		return err
	}
	return writeQueue(q.path("sending.jsonl"), rest)
}

// unique leaves out the calls that were sent, and keeps the decision with the
// most worth of those that are in all twice.
func (q Queue) unique(all []queued) []queued {
	sent := q.lastSent()
	at := map[string]int{}
	var out []queued
	for _, d := range all {
		if d.Call == "" {
			out = append(out, d)
			continue
		}
		if s, ok := sent[d.Call]; ok && s.ID != d.ID {
			continue
		}
		if i, ok := at[d.Call]; ok {
			if d.worth() > out[i].worth() {
				out[i] = d
			}
			continue
		}
		at[d.Call] = len(out)
		out = append(out, d)
	}
	return out
}

type sentCall struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

func (q Queue) lastSent() map[string]sentCall { return readMap[sentCall](q.path("sent.json")) }

// sent remembers the last calls in batch, since their repetition can still
// come.
func (q Queue) sent(batch []queued) error {
	calls := q.lastSent()
	last := time.Time{}
	for _, d := range batch {
		if d.Call != "" {
			calls[d.Call] = sentCall{d.ID, d.DecidedAt}
		}
		if d.DecidedAt.After(last) {
			last = d.DecidedAt
		}
	}
	for call, s := range calls {
		if last.Sub(s.At) > repeatTime {
			delete(calls, call)
		}
	}
	return writeMap(q.path("sent.json"), calls)
}
