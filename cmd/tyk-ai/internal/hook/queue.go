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
	"io"
	"io/fs"
	mathrand "math/rand/v2"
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
	// QueueLimit is how many bytes the queue may have before MakeRoom drops
	// decisions: it is several thousand of them. Until a sync gets to that, half
	// as much again fits. As much, and the less than MaxBatch of the last time, can
	// be on its way to Studio.
	QueueLimit = 4 << 20
	// repeatTime is how long sent.json remembers a call.
	repeatTime = 10 * time.Minute
)

// Queue is the decisions that Studio does not have yet, in the directory of a
// Cache:
//
//	queue.jsonl    new ones, appended by any number of hooks
//	sending.jsonl  those that Send works on, which only it changes
//	sent.json      the calls of the last ones sent
//	dropped.json   how many were lost, by user, and dropping.json, what Studio is told
//	*.new          what replace puts in the place of queue.jsonl and dropped.json
type Queue struct {
	Dir string
	// Login and User are the IDs of the sign-in there is now and of its user
	// (login.Manager.LoginUser), "" if there is none. What is added is the user's.
	// Sent is what is theirs, and what was made without a sign-in. The rest waits
	// for its user, as long as there is room.
	Login, User string
	limit       int64 // 0 is QueueLimit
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

func (q Queue) room() int64 { return cmp.Or(q.limit, QueueLimit) }

func (q Queue) size() int64 {
	info, err := os.Stat(q.path("queue.jsonl"))
	if err != nil {
		return 0
	}
	return info.Size()
}

// Full reports whether there is something for MakeRoom to do.
func (q Queue) Full() bool { return q.size() > q.room() }

// Add appends d. The hook can be ended at any moment, so it never rewrites the
// queue. If no sync has made room for so long that the last of it is used up, d is
// only counted, whatever it is: also a denied call, while older allowed ones stay.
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
	if q.size()+int64(len(line))+2 > q.room()*3/2 {
		return q.drop(map[string]int{q.tag(): 1})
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

// MakeRoom drops decisions if the queue is full, and counts them. It is for a
// sync, which has the time.
func (q Queue) MakeRoom(ctx context.Context) error {
	unlock, err := q.onlySender(ctx)
	if unlock == nil {
		return err
	}
	defer unlock()
	if !q.Full() {
		return nil
	}
	raw, err := q.snapshot(ctx)
	if err != nil {
		return err
	}
	all, err := parseQueue(raw)
	if err != nil {
		return err
	}
	kept, dropped, err := shrink(all, q.room()*3/4)
	if err != nil {
		return err
	}
	return q.replace(ctx, len(raw), kept, dropped)
}

// snapshot is the queue as it is now. Only its size is taken with the lock, so
// that a hook need not wait. The caller has the lock for sending, with which
// nothing but Add changes the queue.
func (q Queue) snapshot(ctx context.Context) ([]byte, error) {
	size, err := q.prepare(ctx)
	if err != nil || size == 0 {
		return nil, err
	}
	raw, err := userdir.ReadFile(q.path("queue.jsonl"))
	if err != nil {
		return nil, err
	}
	return raw[:min(size, int64(len(raw)))], nil
}

// prepare ends or undoes what was left by processes that were ended while they
// changed the queue, and returns its size.
func (q Queue) prepare(ctx context.Context) (size int64, err error) {
	unlock, err := q.lock(ctx, "queue.lock")
	if err != nil {
		return 0, err
	}
	defer unlock()
	if err := q.finishRoom(); err != nil {
		return 0, err
	}
	// These are only written with the locks that are held here.
	left := []string{q.path("queue.new")}
	for _, file := range []string{"dropped.json", "dropped.new", "dropping.json", "sending.jsonl", "sent.json"} {
		temporary, _ := filepath.Glob(q.path("." + file + "-*"))
		left = append(left, temporary...)
	}
	for _, path := range left {
		if err := userdir.Remove(path); err != nil {
			return 0, err
		}
	}
	return q.size(), nil
}

// replace puts lines in the place of the first bytes of the queue, which are
// those of a snapshot, and adds dropped to the numbers. What the hooks added
// since stays. If it is ended half way, the queue and the numbers are still those
// of before, or both are the new ones (finishRoom).
func (q Queue) replace(ctx context.Context, first int, lines []byte, dropped map[string]int) error {
	f, err := os.OpenFile(q.path("queue.new"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(lines); err != nil {
		return err
	}
	if err := f.Sync(); err != nil { // most of the work, before the lock
		return err
	}
	unlock, err := q.lock(ctx, "queue.lock")
	if err != nil {
		return err
	}
	defer unlock()
	added, err := readFrom(q.path("queue.jsonl"), int64(first))
	if err != nil {
		return err
	}
	if _, err := f.Write(added); err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	if len(dropped) > 0 {
		if err := writeMap(q.path("dropped.new"), q.withDropped(dropped)); err != nil {
			return err
		}
	}
	if err := userdir.Rename(q.path("queue.new"), q.path("queue.jsonl")); err != nil {
		return err
	}
	return q.finishRoom()
}

// finishRoom ends what replace began to put in place. The new numbers count once
// queue.new has become the queue. It has to come before any other use of
// dropped.json, with the lock of the queue. It leaves queue.new alone, which a
// sync may be writing.
func (q Queue) finishRoom() error {
	if _, err := os.Stat(q.path("dropped.new")); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	_, err := os.Stat(q.path("queue.new"))
	switch {
	case err == nil:
		return userdir.Remove(q.path("dropped.new"))
	case errors.Is(err, fs.ErrNotExist):
		return userdir.Rename(q.path("dropped.new"), q.path("dropped.json"))
	}
	return err
}

func readFrom(path string, at int64) ([]byte, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.Seek(at, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

// shrink drops decisions until at most keep bytes are left, and counts them by
// user.
func shrink(all []queued, keep int64) (kept []byte, dropped map[string]int, err error) {
	lines, size := make([][]byte, len(all)), int64(0)
	for i, d := range all {
		if lines[i], err = json.Marshal(d); err != nil {
			return nil, nil, err
		}
		size += int64(len(lines[i])) + 2
	}
	dropped = map[string]int{}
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
	return out.Bytes(), dropped, nil
}

// Dropped is how many decisions did not fit, or were refused on their own, for
// Studio to be told once.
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

// SendDropped gives the number of lost decisions to send, if there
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
	if err := q.finishRoom(); err != nil {
		return err
	}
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

// drop counts lost decisions, by user.
func (q Queue) drop(more map[string]int) error {
	if err := q.finishRoom(); err != nil {
		return err
	}
	return writeMap(q.path("dropped.json"), q.withDropped(more))
}

// withDropped are the numbers of dropped.json and more.
func (q Queue) withDropped(more map[string]int) map[string]Dropped {
	all := q.dropped("dropped.json")
	for user, n := range more {
		d := all[user]
		all[user] = Dropped{ID: cmp.Or(d.ID, randomID()), Count: d.Count + n}
	}
	return all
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
	return parseQueue(raw)
}

func parseQueue(raw []byte) ([]queued, error) {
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
	lines, err := queueLines(all)
	if err != nil {
		return err
	}
	return userdir.WriteFile(path, lines)
}

func queueLines(all []queued) ([]byte, error) {
	var out bytes.Buffer
	for _, d := range all {
		line, err := json.Marshal(d)
		if err != nil {
			return nil, err
		}
		out.Write(append(line, '\n'))
	}
	return out.Bytes(), nil
}

// MaxBatch is how many decisions Studio takes at a time (toolrules.MaxBatch).
const MaxBatch = 500

// ErrRefused: the same batch is refused each time, by Studio or by something in
// front of it. A smaller one may not be.
var ErrRefused = errors.New("the decisions are refused")

// ErrGivenUp: some decisions are lost, and the others were sent.
var ErrGivenUp = errors.New("decisions are given up")

// Send gives all decisions to send, in batches. A batch stays here until send
// returns nil, and is then sent again with the same ids, which Studio stores
// once. Of a batch that is refused, only the decisions that are refused on their
// own are given up, and counted as dropped. That takes another one that is stored
// after that, or else everything may be refused. Only one process sends at a time:
// for another one, Send does nothing.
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
			err = fmt.Errorf("%w: %d, which are refused also on their own", ErrGivenUp, lost)
		default: // it is not ErrGivenUp, since the others were not all sent
			err = fmt.Errorf("%w (and %d given up, which are refused also on their own)", err, lost)
		}
	}()
	// An upload has half of what was refused, and twice what got through.
	size := MaxBatch
	for {
		batch, last, err := q.next(ctx)
		if err != nil {
			return err
		}
		for len(batch) > 0 {
			n := min(len(batch), size)
			err := sendAll(ctx, batch[:n], send)
			switch {
			case err == nil:
				if err := q.sent(batch[:n]); err != nil {
					return err
				}
				size = min(2*n, MaxBatch)
			case !errors.Is(err, ErrRefused):
				return err
			case n > 1:
				size = n / 2
				continue
			default:
				if batch, err = q.passOver(ctx, batch, send, err); err != nil {
					return err
				}
				lost++
				size = MaxBatch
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

// passOver counts the first decision of batch as dropped, which is refused on its
// own, if another one is stored now. Else the error is refused, or what else went
// wrong with another one. The batch it returns is without that one.
func (q Queue) passOver(ctx context.Context, batch []queued, send func(context.Context, []Decision) error, refused error) ([]queued, error) {
	i := 0
	for _, at := range others(batch) {
		err := sendAll(ctx, batch[at:at+1], send)
		if err == nil {
			i = at
			break
		}
		if !errors.Is(err, ErrRefused) {
			return nil, err
		}
	}
	if i == 0 {
		return nil, refused
	}
	if err := q.sent(batch[i : i+1]); err != nil {
		return nil, err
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

// others picks up to four decisions of batch to try in place of its first one: the
// shortest one, which has the best chance with a limit on the size, and then any.
// They are not the same in the next sync, so that no few refused ones can hold up
// the others for ever.
func others(batch []queued) []int {
	least, size := 0, 0
	for i, d := range batch {
		if raw, err := json.Marshal(d.Decision); i > 0 && err == nil && (least == 0 || len(raw) < size) {
			least, size = i, len(raw)
		}
	}
	if least == 0 {
		return nil
	}
	out := []int{least}
	for _, i := range mathrand.Perm(len(batch)) {
		if len(out) < 4 && i != 0 && i != least {
			out = append(out, i)
		}
	}
	return out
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
	raw, err := q.snapshot(ctx)
	if err != nil {
		return nil, false, err
	}
	all, err := parseQueue(raw)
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
	lines, err := queueLines(others)
	if err != nil {
		return nil, false, err
	}
	if err := q.replace(ctx, len(raw), lines, nil); err != nil {
		return nil, false, err
	}
	return q.unique(all), last, nil
}

// putBack moves others from sending.jsonl to the front of the queue, and leaves rest.
func (q Queue) putBack(ctx context.Context, others, rest []queued) error {
	raw, err := q.snapshot(ctx)
	if err != nil {
		return err
	}
	lines, err := queueLines(others)
	if err != nil {
		return err
	}
	if err := q.replace(ctx, len(raw), append(lines, raw...), nil); err != nil {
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
