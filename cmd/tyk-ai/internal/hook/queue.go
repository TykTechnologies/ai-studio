package hook

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
}

func randomID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func callKey(e *Event) string {
	if e.Session == "" || e.ToolUse == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(e.Session + "\x00" + e.ToolUse))
	return hex.EncodeToString(sum[:12])
}

const (
	// queueLimit is the most bytes in the queue: more than 10,000 decisions.
	// The same can be on its way to Studio.
	queueLimit = 4 << 20
	// queueKeep is how much is kept when it is full, so that it is not
	// rewritten for each decision after that.
	queueKeep = queueLimit * 3 / 4
	// repeatTime is how long after a call the same one is a repetition.
	repeatTime = 10 * time.Minute
)

// Queue is the decisions that Studio does not have yet, in the directory of a
// Cache:
//
//	queue.jsonl    new ones, appended by any number of hooks
//	sending.jsonl  those that Send works on, which only it changes
//	sent.json      the calls of the last ones sent
//	dropped.json   how many did not fit, and dropping.json, what Studio is told
type Queue struct {
	Dir   string
	limit int64 // 0 is queueLimit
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
	line, err := json.Marshal(queued{*d, d.call})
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
	dropped := 0
	for worth := 0; worth <= 2 && size > keep; worth++ {
		for i, d := range all {
			if size > keep && lines[i] != nil && d.worth() == worth {
				size -= int64(len(lines[i])) + 2
				lines[i] = nil
				dropped++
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

func (q Queue) dropped(file string) (d Dropped) {
	if raw, err := userdir.ReadFile(q.path(file)); err == nil {
		_ = json.Unmarshal(raw, &d)
	}
	return d
}

// SendDropped gives the number of decisions that did not fit to send, if there
// are any: the same number with the same id until send returns nil.
func (q Queue) SendDropped(ctx context.Context, send func(context.Context, Dropped) error) error {
	unlock, err := q.onlySender(ctx)
	if unlock == nil {
		return err
	}
	defer unlock()
	d := q.dropped("dropping.json")
	if d.Count == 0 {
		unlock, err := q.lock(ctx, "queue.lock")
		if err != nil {
			return err
		}
		if d = q.dropped("dropped.json"); d.Count > 0 {
			err = os.Rename(q.path("dropped.json"), q.path("dropping.json"))
		}
		unlock()
		if err != nil || d.Count == 0 {
			return err
		}
	}
	if err := send(ctx, d); err != nil {
		return err
	}
	return userdir.Remove(q.path("dropping.json"))
}

func (q Queue) drop(n int) error {
	if n == 0 {
		return nil
	}
	d := q.dropped("dropped.json")
	if d.ID == "" {
		d.ID = randomID()
	}
	d.Count += n
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return userdir.WriteFile(q.path("dropped.json"), raw)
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

// Send gives all decisions to send, in batches. A batch stays here until send
// returns nil, and is then sent again with the same ids, which Studio stores
// once. Of a batch that Studio refuses, only the decisions that it refuses on
// their own are given up. Only one process sends at a time: for another one,
// Send does nothing.
func (q Queue) Send(ctx context.Context, send func(context.Context, []Decision) error) error {
	unlock, err := q.onlySender(ctx)
	if unlock == nil {
		return err
	}
	defer unlock()
	for {
		batch, last, err := q.next(ctx)
		if err != nil {
			return err
		}
		for len(batch) > 0 {
			n := min(len(batch), MaxBatch)
			if err := q.try(ctx, batch[:n], send); err != nil {
				return err
			}
			if err := q.sent(batch[:n]); err != nil {
				return err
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

func (q Queue) try(ctx context.Context, batch []queued, send func(context.Context, []Decision) error) error {
	out := make([]Decision, len(batch))
	for i, d := range batch {
		out[i] = d.Decision
	}
	err := send(ctx, out)
	if !errors.Is(err, ErrRefused) {
		return err
	}
	if len(batch) == 1 {
		return nil
	}
	half := len(batch) / 2
	if err := q.try(ctx, batch[:half], send); err != nil {
		return err
	}
	return q.try(ctx, batch[half:], send)
}

// next returns what is to be sent now: the rest of the last time, or else what
// is in the queue, without the calls that are in it twice. It is the last if it
// has all of a queue that is not a backlog: what comes meanwhile waits for the
// next time, so that it is not sent one by one.
func (q Queue) next(ctx context.Context) (batch []queued, last bool, err error) {
	rest, err := readQueue(q.path("sending.jsonl"))
	if err != nil {
		return nil, false, err
	}
	if rest = q.unique(rest); len(rest) > 0 {
		return rest, false, nil
	}
	unlock, err := q.lock(ctx, "queue.lock")
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	all, err := readQueue(q.path("queue.jsonl"))
	if err != nil || len(all) == 0 {
		return nil, true, err
	}
	if err := writeQueue(q.path("sending.jsonl"), all); err != nil {
		return nil, false, err
	}
	// If this fails, the decisions are in both files, and Studio stores them
	// once.
	if err := userdir.Remove(q.path("queue.jsonl")); err != nil {
		return nil, false, err
	}
	return q.unique(all), len(all) < MaxBatch, nil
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

func (q Queue) lastSent() map[string]sentCall {
	out := map[string]sentCall{}
	if raw, err := userdir.ReadFile(q.path("sent.json")); err == nil && json.Unmarshal(raw, &out) != nil {
		return map[string]sentCall{}
	}
	return out
}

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
	raw, err := json.Marshal(calls)
	if err != nil {
		return err
	}
	return userdir.WriteFile(q.path("sent.json"), raw)
}
