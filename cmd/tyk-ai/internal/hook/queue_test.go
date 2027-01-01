package hook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
	require.ErrorIs(t, q.Send(t.Context(), s.send), ErrGivenUp)
	assert.Len(t, s.stored, 8, "only the bad one is lost")
	assert.NotContains(t, s.stored, "id4")
	assert.Equal(t, 1, q.dropped("dropped.json")[""].Count)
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
			require.NoError(t, q.MakeRoom(t.Context()))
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

// behindLimit is a studio behind something that takes at most limit bytes.
func behindLimit(limit int) (s *studio, tries *int) {
	tries = new(int)
	s = &studio{stored: map[string]int{}}
	s.answer = func(batch []Decision) (bool, error) {
		*tries++
		if raw, _ := json.Marshal(batch); len(raw) > limit {
			return false, ErrRefused
		}
		return true, nil
	}
	return s, tries
}

func large(d *Decision) { d.SessionID = strings.Repeat("s", 2000) }

// TestQueue_TooLarge: a decision that is too large on its own does not hold up the
// others, wherever it is. It is counted, and the error says so.
func TestQueue_TooLarge(t *testing.T) {
	for _, at := range [][]int{{0}, {7}, {18}, {0, 1}, {0, 1, 2, 3, 17}} {
		q := Queue{Dir: t.TempDir(), Login: "l", User: "u"}
		for i := range 20 {
			d := decision(fmt.Sprint("id", i))
			if slices.Contains(at, i) {
				large(d)
			}
			require.NoError(t, q.Add(t.Context(), d))
		}
		s, _ := behindLimit(1000)
		err := q.Send(t.Context(), s.send)
		require.ErrorIs(t, err, ErrGivenUp, at)
		assert.ErrorContains(t, err, fmt.Sprintf(": %d, which are refused also on their own", len(at)))
		assert.Len(t, s.stored, 20-len(at), at)
		assert.Equal(t, len(at), q.dropped("dropped.json")["u"].Count, at)
		for id, n := range s.stored {
			assert.Equal(t, 1, n, id)
		}
		require.NoError(t, q.Send(t.Context(), s.send), "nothing is left")
	}
}

// TestQueue_LargeOnesWait: what is too large waits if no other one is left that can
// show that it is the decision. The next ones do.
func TestQueue_LargeOnesWait(t *testing.T) {
	q := Queue{Dir: t.TempDir(), Login: "l", User: "u"}
	s, _ := behindLimit(1000)
	add := func(id string, change ...func(*Decision)) {
		require.NoError(t, q.Add(t.Context(), decision(id, change...)))
	}
	add("small1")
	add("large1", large)
	add("large2", large)
	for range 2 {
		err := q.Send(t.Context(), s.send)
		require.ErrorIs(t, err, ErrRefused)
		require.NotErrorIs(t, err, ErrGivenUp)
	}
	assert.Equal(t, map[string]int{"small1": 1}, s.stored)
	assert.Empty(t, q.dropped("dropped.json"))
	add("small2")
	add("small3")
	require.ErrorIs(t, q.Send(t.Context(), s.send), ErrGivenUp)
	assert.Equal(t, map[string]int{"small1": 1, "small2": 1, "small3": 1}, s.stored)
	assert.Equal(t, 2, q.dropped("dropped.json")["u"].Count)
	require.NoError(t, q.Send(t.Context(), s.send))
}

// TestQueue_OtherFails: the error is that of the other one if it does not get
// through for another reason.
func TestQueue_OtherFails(t *testing.T) {
	q := Queue{Dir: t.TempDir(), Login: "l", User: "u"}
	require.NoError(t, q.Add(t.Context(), decision("large", large)))
	require.NoError(t, q.Add(t.Context(), decision("small")))
	s, _ := behindLimit(1000)
	offline := errors.New("no network")
	err := q.Send(t.Context(), func(ctx context.Context, d []Decision) error {
		if _, err := s.answer(d); err != nil {
			return err
		}
		return offline
	})
	require.ErrorIs(t, err, offline)
	require.NotErrorIs(t, err, ErrRefused)
	assert.Empty(t, q.dropped("dropped.json"))
	require.ErrorIs(t, q.Send(t.Context(), s.send), ErrGivenUp, "both are still there")
}

// TestQueue_GivenUpWhileHooksCount: both change the same number.
func TestQueue_GivenUpWhileHooksCount(t *testing.T) {
	const each = 50
	q := Queue{Dir: t.TempDir(), Login: "l", User: "u"}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range each {
			unlock, err := q.lock(context.Background(), "queue.lock")
			if assert.NoError(t, err) {
				assert.NoError(t, q.drop(map[string]int{"u": 1}))
				unlock()
			}
		}
	}()
	for i := range each {
		require.NoError(t, q.Add(t.Context(), decision(fmt.Sprint("large", i), large)))
		require.NoError(t, q.Add(t.Context(), decision(fmt.Sprint("small", i))))
		s, _ := behindLimit(1000)
		require.ErrorIs(t, q.Send(t.Context(), s.send), ErrGivenUp)
	}
	<-done
	assert.Equal(t, 2*each, q.dropped("dropped.json")["u"].Count)
}

// TestQueue_NothingGetsThrough: if single decisions are all too large, all of them
// stay, with few tries. It is the same with only one, until another one comes that
// gets through.
func TestQueue_NothingGetsThrough(t *testing.T) {
	q := Queue{Dir: t.TempDir(), Login: "l", User: "u"}
	for i := range 400 {
		require.NoError(t, q.Add(t.Context(), decision(fmt.Sprint("id", i))))
	}
	s, tries := behindLimit(10)
	for range 3 {
		*tries = 0
		require.ErrorIs(t, q.Send(t.Context(), s.send), ErrRefused)
		assert.LessOrEqual(t, *tries, 13, "9 from 400 down to 1, and 4 others alone")
	}
	assert.Empty(t, q.dropped("dropped.json"))
	s, _ = behindLimit(1 << 20)
	require.NoError(t, q.Send(t.Context(), s.send))
	assert.Len(t, s.stored, 400)

	require.NoError(t, q.Add(t.Context(), decision("large", large)))
	s, _ = behindLimit(1000)
	for range 2 {
		require.ErrorIs(t, q.Send(t.Context(), s.send), ErrRefused)
	}
	assert.Empty(t, q.dropped("dropped.json"))
	require.NoError(t, q.Add(t.Context(), decision("later")))
	require.ErrorIs(t, q.Send(t.Context(), s.send), ErrGivenUp)
	assert.Equal(t, map[string]int{"later": 1}, s.stored)
	assert.Equal(t, 1, q.dropped("dropped.json")["u"].Count)
}

// TestQueue_StopsGettingThrough: from some time on nothing gets through any more.
// No decision is given up for what got through before.
func TestQueue_StopsGettingThrough(t *testing.T) {
	q := Queue{Dir: t.TempDir(), Login: "l", User: "u"}
	for i := range 100 {
		require.NoError(t, q.Add(t.Context(), decision(fmt.Sprint("id", i))))
	}
	all, _ := behindLimit(300)
	none, _ := behindLimit(10)
	uploads := 0
	require.ErrorIs(t, q.Send(t.Context(), func(ctx context.Context, d []Decision) error {
		if uploads++; uploads > 20 {
			return none.send(ctx, d)
		}
		return all.send(ctx, d)
	}), ErrRefused)
	assert.NotEmpty(t, all.stored)
	assert.Empty(t, q.dropped("dropped.json"))
	require.NoError(t, q.Send(t.Context(), func(ctx context.Context, d []Decision) error {
		for _, d := range d {
			assert.Zero(t, all.stored[d.ID], "%s is stored already", d.ID)
			all.stored[d.ID]++
		}
		return nil
	}))
	assert.Len(t, all.stored, 100)
}

// TestQueue_Progress: what Studio has stored is not sent again when a later upload
// fails, so that a limit for a few decisions only takes more syncs.
func TestQueue_Progress(t *testing.T) {
	q := Queue{Dir: t.TempDir(), Login: "l", User: "u"}
	for i := range 300 {
		require.NoError(t, q.Add(t.Context(), decision(fmt.Sprintf("id%03d", i))))
	}
	s, _ := behindLimit(300) // two or three
	ended := errors.New("the time is over")
	syncs := 0
	for err := error(nil); ; syncs++ {
		stored := len(s.stored)
		uploads := 0
		err = q.Send(t.Context(), func(ctx context.Context, d []Decision) error {
			if uploads++; uploads > 50 {
				return ended
			}
			return s.send(ctx, d)
		})
		if err == nil {
			break
		}
		require.ErrorIs(t, err, ended)
		require.Greater(t, len(s.stored), stored+20)
	}
	assert.Positive(t, syncs)
	assert.Len(t, s.stored, 300)
	for id, n := range s.stored {
		assert.Equal(t, 1, n, id)
	}
}

// TestQueue_ManyRefused: several that are refused on their own, also the shortest
// ones, do not hold up the others for ever.
func TestQueue_ManyRefused(t *testing.T) {
	q, s := Queue{Dir: t.TempDir(), Login: "l", User: "u"}, &studio{stored: map[string]int{}}
	for i := range 20 {
		id := fmt.Sprint("b", i)
		if i%2 == 1 {
			id = fmt.Sprint("good", i)
		}
		require.NoError(t, q.Add(t.Context(), decision(id)))
	}
	s.answer = func(batch []Decision) (bool, error) {
		if slices.ContainsFunc(batch, func(d Decision) bool { return d.ID[0] == 'b' }) {
			return false, ErrRefused
		}
		return true, nil
	}
	for range 200 {
		_ = q.Send(t.Context(), s.send)
	}
	assert.Len(t, s.stored, 10)
	// The last ones wait if no other one is left.
	left, err := readQueue(q.path("sending.jsonl"))
	require.NoError(t, err)
	lost := q.dropped("dropped.json")["u"].Count
	assert.Positive(t, lost)
	assert.Equal(t, 10, lost+len(left))
}

// TestQueue_GivenUpThenFails: some are given up, and a later upload fails. The
// error is that one, with the number, which goes out with a later sync.
func TestQueue_GivenUpThenFails(t *testing.T) {
	q := Queue{Dir: t.TempDir(), Login: "l", User: "u"}
	require.NoError(t, q.Add(t.Context(), decision("large", large)))
	for i := range 5 {
		require.NoError(t, q.Add(t.Context(), decision(fmt.Sprint("id", i))))
	}
	s, _ := behindLimit(1000)
	offline := errors.New("offline")
	err := q.Send(t.Context(), func(ctx context.Context, d []Decision) error {
		if len(s.stored) > 0 {
			return offline
		}
		return s.send(ctx, d)
	})
	require.ErrorIs(t, err, offline)
	require.NotErrorIs(t, err, ErrGivenUp)
	assert.ErrorContains(t, err, "1 given up")
	assert.Len(t, s.stored, 1)

	require.NoError(t, q.Send(t.Context(), s.send))
	assert.Len(t, s.stored, 5)
	count := 0
	require.NoError(t, q.SendDropped(t.Context(), func(_ context.Context, d Dropped) error {
		count += d.Count
		return nil
	}))
	assert.Equal(t, 1, count)
}
