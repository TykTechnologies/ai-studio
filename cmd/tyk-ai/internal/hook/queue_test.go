package hook

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func decision(id string, change ...func(*Decision)) *Decision {
	d := &Decision{ID: id, DecidedAt: time.Now().UTC(), ToolKind: "shell"}
	for _, c := range change {
		c(d)
	}
	return d
}

// studio stores decisions by id, as AI Studio does.
type studio struct {
	stored  map[string]int
	batches []int
	// answer is what happens to a batch, and whether it is stored.
	answer func(batch []Decision) (stored bool, err error)
}

func (s *studio) send(_ context.Context, batch []Decision) error {
	stored, err := true, error(nil)
	if s.answer != nil {
		stored, err = s.answer(batch)
	}
	if stored {
		s.batches = append(s.batches, len(batch))
		for _, d := range batch {
			s.stored[d.ID]++
		}
	}
	return err
}

func TestQueue(t *testing.T) {
	q, s := Queue{Dir: filepath.Join(t.TempDir(), "q")}, &studio{stored: map[string]int{}}
	require.NoError(t, q.Send(t.Context(), s.send), "nothing to send")
	for i := range MaxBatch + 10 {
		require.NoError(t, q.Add(t.Context(), decision(fmt.Sprint("id", i))))
	}
	lost := errors.New("no answer")
	s.answer = func([]Decision) (bool, error) { return false, lost }
	require.ErrorIs(t, q.Send(t.Context(), s.send), lost, "Studio is not reached")
	require.NoError(t, q.Add(t.Context(), decision("later")))
	s.answer = func([]Decision) (bool, error) { return true, lost }
	require.ErrorIs(t, q.Send(t.Context(), s.send), lost, "Studio has stored it, but its answer is lost")
	s.answer = nil
	require.NoError(t, q.Send(t.Context(), s.send))
	assert.Equal(t, []int{MaxBatch, MaxBatch, 10, 1}, s.batches)
	assert.Len(t, s.stored, MaxBatch+11)
	require.NoError(t, q.Send(t.Context(), s.send))
	assert.Len(t, s.batches, 4, "nothing is left")
}

// TestQueue_OnlyRepeated: a repetition that comes alone, after the call was
// sent, does not stop what comes later.
func TestQueue_OnlyRepeated(t *testing.T) {
	q, s := Queue{Dir: t.TempDir()}, &studio{stored: map[string]int{}}
	call := func(d *Decision) { d.call = "c" }
	for i, d := range []*Decision{decision("first", call), decision("again", call), decision("later")} {
		require.NoError(t, q.Add(t.Context(), d))
		if i != 1 {
			require.NoError(t, q.Send(t.Context(), s.send))
		}
	}
	require.NoError(t, q.Add(t.Context(), decision("last", call)))
	require.NoError(t, q.Send(t.Context(), s.send))
	require.NoError(t, q.Add(t.Context(), decision("other")))
	require.NoError(t, q.Send(t.Context(), s.send))
	assert.Equal(t, map[string]int{"first": 1, "later": 1, "other": 1}, s.stored)
}

func TestQueue_Refused(t *testing.T) {
	q, s := Queue{Dir: t.TempDir()}, &studio{stored: map[string]int{}}
	for i := range 9 {
		require.NoError(t, q.Add(t.Context(), decision(fmt.Sprint("id", i))))
	}
	s.answer = func(batch []Decision) (bool, error) {
		for _, d := range batch {
			if d.ID == "id4" {
				return false, ErrRefused
			}
		}
		return true, nil
	}
	require.NoError(t, q.Send(t.Context(), s.send))
	assert.Len(t, s.stored, 8, "only the bad one is lost")
	assert.NotContains(t, s.stored, "id4")
}

func TestQueue_SameCall(t *testing.T) {
	q, s := Queue{Dir: t.TempDir()}, &studio{stored: map[string]int{}}
	call := func(key, outcome string) func(*Decision) {
		return func(d *Decision) { d.call, d.Outcome = key, outcome }
	}
	require.NoError(t, q.Add(t.Context(), decision("one", call("k", ""))))
	require.NoError(t, q.Add(t.Context(), decision("two", call("k", "deny"))))
	require.NoError(t, q.Add(t.Context(), decision("other", call("l", ""))))
	require.NoError(t, q.Send(t.Context(), s.send))
	assert.Equal(t, map[string]int{"two": 1, "other": 1}, s.stored)
	require.NoError(t, q.Add(t.Context(), decision("three", call("k", "deny"))))
	require.NoError(t, q.Send(t.Context(), s.send))
	assert.Equal(t, map[string]int{"two": 1, "other": 1}, s.stored, "also after an upload")
}

func TestQueue_Full(t *testing.T) {
	q := Queue{Dir: t.TempDir(), limit: 3000}
	line := func(i int, outcome, gap string) *Decision {
		return decision(fmt.Sprintf("%03d%s%s", i, outcome, gap), func(d *Decision) { d.Outcome, d.Gap = outcome, gap })
	}
	added := 0
	add := func(n int, outcome, gap string) {
		for range n {
			require.NoError(t, q.Add(t.Context(), line(added, outcome, gap)))
			added++
		}
	}
	kept := func() map[string]int {
		all, err := readQueue(q.path("queue.jsonl"))
		require.NoError(t, err)
		out := map[string]int{}
		for i, d := range all {
			out[d.Outcome+d.Gap]++
			if i > 0 {
				assert.Greater(t, d.ID, all[i-1].ID, "in order")
			}
		}
		out["dropped"] = q.dropped("dropped.json")[""].Count
		assert.Equal(t, added, len(all)+out["dropped"], "each one is there or counted")
		info, err := os.Stat(q.path("queue.jsonl"))
		require.NoError(t, err)
		assert.LessOrEqual(t, info.Size(), q.limit)
		return out
	}
	add(5, "deny", "")
	add(5, "", "gap")
	add(10, "allow", "")
	assert.Zero(t, kept()["dropped"])
	add(20, "", "")
	k := kept()
	assert.Positive(t, k["dropped"])
	assert.Equal(t, []int{5, 5, 10}, []int{k["deny"], k["gap"], k["allow"]}, "calls without a rule go first")
	add(12, "deny", "")
	k = kept()
	assert.Equal(t, []int{17, 5}, []int{k["deny"], k["gap"]}, "then the allowed ones")
	assert.Less(t, k["allow"], 10)
	add(60, "deny", "")
	kept()

	// The number reaches Studio once, though its first answer is lost, and what
	// is dropped meanwhile is counted apart.
	first := q.dropped("dropped.json")[""]
	var told []Dropped
	lost := errors.New("no answer")
	require.ErrorIs(t, q.SendDropped(t.Context(), func(_ context.Context, d Dropped) error { told = append(told, d); return lost }), lost)
	require.NoError(t, q.drop(map[string]int{"": 3}))
	ok := func(_ context.Context, d Dropped) error { told = append(told, d); return nil }
	for range 3 {
		require.NoError(t, q.SendDropped(t.Context(), ok))
	}
	require.Len(t, told, 3)
	assert.Equal(t, []Dropped{first, first}, told[:2])
	assert.Equal(t, 3, told[2].Count)
	assert.NotEqual(t, first.ID, told[2].ID)
}

// TestQueue_Users: what was decided under a sign-in is only sent as its user, and
// waits while another one is signed in.
func TestQueue_Users(t *testing.T) {
	dir := t.TempDir()
	as := func(login, user string) Queue { return Queue{Dir: dir, Login: login, User: user} }
	add := func(q Queue, id string) { require.NoError(t, q.Add(t.Context(), decision(id))) }
	sends := func(q Queue) []string {
		s := &studio{stored: map[string]int{}}
		require.NoError(t, q.Send(t.Context(), s.send))
		return slices.Sorted(maps.Keys(s.stored))
	}
	add(as("", ""), "before")
	add(as("1", "ann"), "a1")
	add(as("2", "bob"), "b1")
	assert.Equal(t, []string{"b1", "before"}, sends(as("2", "bob")))
	assert.Empty(t, sends(as("2", "bob")))
	add(as("3", "ann"), "a2")
	assert.Equal(t, []string{"a1", "a2"}, sends(as("3", "ann")))

	// An older Studio does not say who it is.
	add(as("4", ""), "o1")
	assert.Empty(t, sends(as("5", "")))
	assert.Empty(t, sends(as("5", "bob")))
	assert.Equal(t, []string{"o1"}, sends(as("4", "ann")), "it was updated since")
}

// TestQueue_UserDuringSend: another user signs in while a batch is on its way.
func TestQueue_UserDuringSend(t *testing.T) {
	dir, s, gone := t.TempDir(), &studio{stored: map[string]int{}}, errors.New("another sign-in")
	ann, bob := Queue{Dir: dir, Login: "1", User: "ann"}, Queue{Dir: dir, Login: "2", User: "bob"}
	require.NoError(t, Queue{Dir: dir}.Add(t.Context(), decision("before")))
	for i := range MaxBatch + 1 {
		require.NoError(t, ann.Add(t.Context(), decision(fmt.Sprint("a", i))))
	}
	s.answer = func([]Decision) (bool, error) {
		if len(s.batches) > 0 {
			return false, gone
		}
		return true, nil
	}
	require.ErrorIs(t, ann.Send(t.Context(), s.send), gone)
	require.Len(t, s.stored, MaxBatch)
	s.answer = nil

	require.NoError(t, bob.Add(t.Context(), decision("b")))
	require.NoError(t, bob.Send(t.Context(), s.send))
	assert.Equal(t, []int{MaxBatch, 1}, s.batches)
	assert.Contains(t, s.stored, "b")
	require.NoError(t, Queue{Dir: dir, Login: "3", User: "ann"}.Send(t.Context(), s.send))
	assert.Equal(t, []int{MaxBatch, 1, 2}, s.batches)
	for id, n := range s.stored {
		assert.Equal(t, 1, n, id)
	}
}

// TestQueue_DroppedOfUsers: the numbers that did not fit are apart too.
func TestQueue_DroppedOfUsers(t *testing.T) {
	dir := t.TempDir()
	told := func(login, user string) (counts []int) {
		for range 3 {
			require.NoError(t, Queue{Dir: dir, Login: login, User: user}.SendDropped(t.Context(), func(_ context.Context, d Dropped) error {
				counts = append(counts, d.Count)
				return nil
			}))
		}
		return counts
	}
	require.NoError(t, Queue{Dir: dir}.drop(map[string]int{"": 1, "ann": 2, "bob": 4}))
	assert.ElementsMatch(t, []int{1, 4}, told("2", "bob"))
	assert.Empty(t, told("2", "bob"))
	assert.Equal(t, []int{2}, told("3", "ann"))

	// Room is made without mixing them up. What waits for a user who does not come
	// back is dropped and counted like the rest.
	full := Queue{Dir: t.TempDir(), limit: 3000}
	for i := range 60 {
		full.User = []string{"ann", "bob"}[i%2]
		require.NoError(t, full.Add(t.Context(), decision(fmt.Sprintf("%02d", i))))
	}
	left, err := readQueue(full.path("queue.jsonl"))
	require.NoError(t, err)
	kept := map[string]int{}
	for _, d := range left {
		kept[d.User]++
	}
	dropped := full.dropped("dropped.json")
	for _, user := range []string{"ann", "bob"} {
		assert.Positive(t, dropped[user].Count)
		assert.Equal(t, 30, kept[user]+dropped[user].Count, user)
	}
}

func TestQueue_Damaged(t *testing.T) {
	q, s := Queue{Dir: t.TempDir()}, &studio{stored: map[string]int{}}
	require.NoError(t, q.Add(t.Context(), decision("one")))
	f, err := os.OpenFile(q.path("queue.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString(`{"id":"half","deci`)
	require.NoError(t, errors.Join(err, f.Close()))
	require.NoError(t, q.Add(t.Context(), decision("two")))
	require.NoError(t, q.Send(t.Context(), s.send))
	assert.Equal(t, map[string]int{"one": 1, "two": 1}, s.stored)
}

// TestQueue_Processes: many hooks add while others send.
func TestQueue_Processes(t *testing.T) {
	const processes, each = 8, 40
	if dir := os.Getenv("HOOK_TEST_QUEUE"); dir != "" {
		for i := range each {
			require.NoError(t, Queue{Dir: dir}.Add(t.Context(), decision(os.Getenv("HOOK_TEST_ID")+"-"+strconv.Itoa(i))))
		}
		return
	}
	dir, s := t.TempDir(), &studio{stored: map[string]int{}}
	exe, err := os.Executable()
	require.NoError(t, err)
	var wg sync.WaitGroup
	for p := range processes {
		wg.Go(func() {
			cmd := exec.Command(exe, "-test.run=TestQueue_Processes$")
			cmd.Env = append(os.Environ(), "HOOK_TEST_QUEUE="+dir, "HOOK_TEST_ID="+strconv.Itoa(p))
			out, err := cmd.CombinedOutput()
			assert.NoError(t, err, string(out))
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		require.NoError(t, Queue{Dir: dir}.Send(t.Context(), s.send))
	}
	assert.Len(t, s.stored, processes*each)
	for id, n := range s.stored {
		assert.Equal(t, 1, n, id)
	}
}

func TestQueue_Busy(t *testing.T) {
	q := Queue{Dir: t.TempDir()}
	unlock, err := q.lock(t.Context(), "queue.lock")
	require.NoError(t, err)
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, q.Add(ctx, decision("one")), errBusy)
}
