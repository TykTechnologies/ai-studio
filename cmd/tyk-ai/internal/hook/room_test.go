package hook

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fullQueue has n decisions, which are more than it should.
func fullQueue(t *testing.T, n int) Queue {
	t.Helper()
	q := Queue{Dir: t.TempDir(), Login: "l", User: "u"}
	var all []queued
	for i := range n {
		all = append(all, queued{Decision: *decision(fmt.Sprintf("old%06d", i)), User: "u"})
	}
	lines, err := queueLines(all)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(q.path("queue.jsonl"), lines, 0o600))
	q.limit = int64(len(lines)) - 1
	return q
}

func (q Queue) ids(t *testing.T) map[string]int {
	t.Helper()
	all, err := readQueue(q.path("queue.jsonl"))
	require.NoError(t, err)
	out := map[string]int{}
	for _, d := range all {
		out[d.ID]++
	}
	return out
}

// complete checks that each of made decisions is in the queue once, or counted.
func (q Queue) complete(t *testing.T, made int, msg ...any) {
	t.Helper()
	ids := q.ids(t)
	for id, n := range ids {
		assert.Equal(t, 1, n, id)
	}
	assert.Equal(t, made, len(ids)+q.dropped("dropped.json")["u"].Count, msg...)
}

// files are those in the directory but the locks.
func (q Queue) files(t *testing.T) []string {
	t.Helper()
	all, err := os.ReadDir(q.Dir)
	require.NoError(t, err)
	var out []string
	for _, f := range all {
		if !strings.HasSuffix(f.Name(), ".lock") {
			out = append(out, f.Name())
		}
	}
	return out
}

// TestRoom_HookOnlyAdds: a hook can be ended at any moment, so it does not rewrite
// a full queue. The next sync does.
func TestRoom_HookOnlyAdds(t *testing.T) {
	q := fullQueue(t, 100)
	before, err := os.ReadFile(q.path("queue.jsonl"))
	require.NoError(t, err)
	assert.True(t, q.Full())
	for i := range 5 {
		require.NoError(t, q.Add(t.Context(), decision(fmt.Sprint("new", i))))
	}
	after, err := os.ReadFile(q.path("queue.jsonl"))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(after), string(before)))
	assert.Len(t, q.ids(t), 105)
	assert.Equal(t, []string{"queue.jsonl"}, q.files(t))

	require.NoError(t, q.MakeRoom(t.Context()))
	assert.False(t, q.Full())
	assert.LessOrEqual(t, q.size(), q.limit*3/4)
	q.complete(t, 105)
	assert.Contains(t, q.ids(t), "new4", "the oldest go first")
	assert.Equal(t, []string{"dropped.json", "queue.jsonl"}, q.files(t))
	require.NoError(t, q.MakeRoom(t.Context()))
	q.complete(t, 105, "there is room now")
}

// TestRoom_HardLimit: without any sync the queue does not grow for ever, and what
// does not fit is counted.
func TestRoom_HardLimit(t *testing.T) {
	q := fullQueue(t, 100)
	for i := range 200 {
		require.NoError(t, q.Add(t.Context(), decision(fmt.Sprint("new", i))))
	}
	assert.LessOrEqual(t, q.size(), q.limit*3/2)
	assert.Positive(t, q.dropped("dropped.json")["u"].Count)
	q.complete(t, 300)
	require.NoError(t, q.MakeRoom(t.Context()))
	assert.LessOrEqual(t, q.size(), q.limit*3/4)
	q.complete(t, 300)
}

// TestRoom_Ended: a process was ended at a step of replace. Whatever comes next,
// each decision is in the queue or counted once, and nothing else is left.
func TestRoom_Ended(t *testing.T) {
	write := func(t *testing.T, path string, raw []byte) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, raw, 0o600))
	}
	for name, leave := range map[string]func(t *testing.T, q Queue, queue, number []byte){
		"part of the new queue": func(t *testing.T, q Queue, queue, _ []byte) {
			write(t, q.path("queue.new"), queue[:len(queue)/2])
		},
		"no new number": func(t *testing.T, q Queue, queue, _ []byte) {
			write(t, q.path("queue.new"), queue)
			write(t, q.path(".dropped.new-123"), nil)
		},
		"nothing in place, or nothing deleted": func(t *testing.T, q Queue, queue, number []byte) {
			write(t, q.path("queue.new"), queue)
			write(t, q.path("dropped.new"), number)
		},
		"the queue in place": func(t *testing.T, q Queue, queue, number []byte) {
			write(t, q.path("queue.jsonl"), queue)
			write(t, q.path("dropped.new"), number)
		},
		"all in place": func(t *testing.T, q Queue, queue, number []byte) {
			write(t, q.path("queue.jsonl"), queue)
			write(t, q.path("dropped.json"), number)
		},
		"a hook while it counted": func(t *testing.T, q Queue, _, _ []byte) {
			write(t, q.path(".dropped.json-123"), []byte("{"))
		},
		"an upload while it wrote": func(t *testing.T, q Queue, _, _ []byte) {
			for _, file := range []string{"sending.jsonl", "sent.json", "dropping.json"} {
				write(t, q.path("."+file+"-123"), []byte("{"))
			}
		},
	} {
		for next, do := range map[string]func(t *testing.T, q Queue) (added int){
			"making room": func(t *testing.T, q Queue) int { return 0 },
			"making room twice": func(t *testing.T, q Queue) int {
				q.limit /= 2
				require.NoError(t, q.MakeRoom(t.Context()))
				return 0
			},
			"a hook": func(t *testing.T, q Queue) int {
				require.NoError(t, q.Add(t.Context(), decision("new")))
				return 1
			},
			"a hook that only counts": func(t *testing.T, q Queue) int {
				q.limit = 1
				_, err := os.Stat(q.path("queue.new"))
				before := err == nil
				require.NoError(t, q.Add(t.Context(), decision("new")))
				_, err = os.Stat(q.path("queue.new"))
				assert.Equal(t, before, err == nil, "a sync may be writing it")
				return 1
			},
			"an upload of the number": func(t *testing.T, q Queue) int {
				told := 0
				require.NoError(t, q.SendDropped(t.Context(), func(_ context.Context, d Dropped) error { told += d.Count; return nil }))
				return -told
			},
		} {
			t.Run(name+", then "+next, func(t *testing.T) {
				q := fullQueue(t, 100)
				require.NoError(t, q.drop(map[string]int{"u": 7}))
				old, err := os.ReadFile(q.path("queue.jsonl"))
				require.NoError(t, err)
				oldNumber, err := os.ReadFile(q.path("dropped.json"))
				require.NoError(t, err)
				require.NoError(t, q.MakeRoom(t.Context()))
				queue, err := os.ReadFile(q.path("queue.jsonl"))
				require.NoError(t, err)
				number, err := os.ReadFile(q.path("dropped.json"))
				require.NoError(t, err)
				write(t, q.path("queue.jsonl"), old)
				write(t, q.path("dropped.json"), oldNumber)

				leave(t, q, queue, number)
				made := 107 + do(t, q)
				q.limit /= 2 // there is something to do in any case
				require.NoError(t, q.MakeRoom(t.Context()))
				q.complete(t, made)
				for _, file := range q.files(t) {
					assert.Contains(t, []string{"dropped.json", "queue.jsonl"}, file)
				}
			})
		}
	}
}

// TestRoom_Killed: the same with processes that are really ended, at any time,
// while hooks add decisions.
func TestRoom_Killed(t *testing.T) {
	if dir := os.Getenv("HOOK_TEST_ROOM"); dir != "" {
		q := Queue{Dir: dir, Login: "l", User: "u", limit: 100_000}
		for {
			require.NoError(t, q.MakeRoom(t.Context()))
		}
	}
	const old = 5000
	q := fullQueue(t, old)
	exe, err := os.Executable()
	require.NoError(t, err)
	added := 0
	for i := range 40 {
		cmd := exec.Command(exe, "-test.run=TestRoom_Killed$")
		cmd.Env = append(os.Environ(), "HOOK_TEST_ROOM="+q.Dir)
		require.NoError(t, cmd.Start())
		for end := time.Now().Add(time.Duration(10+3*i) * time.Millisecond); time.Now().Before(end); time.Sleep(time.Millisecond) {
			require.NoError(t, q.Add(t.Context(), decision(fmt.Sprintf("new%06d", added))))
			added++
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if i%2 == 0 { // full again
			for range 500 {
				require.NoError(t, q.Add(t.Context(), decision(fmt.Sprintf("new%06d", added))))
				added++
			}
		}
	}
	q.limit = 10_000
	require.NoError(t, q.MakeRoom(t.Context()))
	q.complete(t, old+added)
	assert.Equal(t, []string{"dropped.json", "queue.jsonl"}, q.files(t))
}

// TestRoom_AddedMeanwhile: what hooks add while a sync changes the queue stays, in
// each of the places that do.
func TestRoom_AddedMeanwhile(t *testing.T) {
	q := fullQueue(t, 10)
	raw, err := q.snapshot(t.Context())
	require.NoError(t, err)
	require.NoError(t, q.Add(t.Context(), decision("new")))
	require.NoError(t, q.replace(t.Context(), len(raw), nil, nil))
	assert.Equal(t, map[string]int{"new": 1}, q.ids(t))

	dir := t.TempDir()
	done := make(chan int)
	go func() {
		n := 0
		defer func() { done <- n }()
		for n < 3000 {
			user := []string{"ann", "ben"}[n%2]
			if !assert.NoError(t, Queue{Dir: dir, Login: user, User: user}.Add(t.Context(), decision(fmt.Sprintf("%06d", n)))) {
				return
			}
			n++
		}
	}()
	s := &studio{stored: map[string]int{}}
	sync := func(user string, err error) {
		q := Queue{Dir: dir, Login: user, User: user, limit: 20_000}
		s.answer = func([]Decision) (bool, error) { return err == nil, err }
		if got := q.Send(t.Context(), s.send); got != nil || err == nil { // nil if there was nothing to send
			require.ErrorIs(t, got, err)
		}
		require.NoError(t, q.MakeRoom(t.Context()))
	}
	for range 30 {
		sync("ann", errBusy) // ann's stay on their way, and go back for ben
		sync("ben", nil)
		sync("ann", nil)
	}
	made := <-done
	sync("ann", nil)
	sync("ben", nil)
	lost := 0
	for _, d := range (Queue{Dir: dir}).dropped("dropped.json") {
		lost += d.Count
	}
	assert.Equal(t, made, len(s.stored)+lost)
	for id, n := range s.stored {
		assert.Equal(t, 1, n, id)
	}
	temporary, err := filepath.Glob(filepath.Join(dir, ".*"))
	require.NoError(t, err)
	assert.Empty(t, temporary)
}
