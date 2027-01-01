package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/hook"
)

// queueDir is where the decisions wait. There have to be some.
func (f *hookFixture) queueDir() string {
	f.t.Helper()
	queues, err := filepath.Glob(filepath.Join(f.dir, "user", "rules", "*", "queue.jsonl"))
	require.NoError(f.t, err)
	require.Len(f.t, queues, 1)
	return filepath.Dir(queues[0])
}

// always answers each upload with status and body, and stores it or not.
func always(stored bool, status int, body string) func(int, http.ResponseWriter) bool {
	return func(_ int, w http.ResponseWriter) bool {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
		return stored
	}
}

const (
	webPage        = "<!doctype html><html><body>AI Studio</body></html>"
	invalidRequest = `{"error":"invalid_request","error_description":"No."}`
)

// TestHook_NotStudio: something else answers in the place of AI Studio, such as
// an older release that serves its web page for any address, or the sign-in of a
// proxy. Decisions, and the number of lost ones, are only gone from here once AI
// Studio itself says what became of them.
func TestHook_NotStudio(t *testing.T) {
	for name, other := range map[string]struct {
		status int
		body   string
	}{
		"web page":        {http.StatusOK, webPage},
		"empty":           {http.StatusOK, ""},
		"no content":      {http.StatusNoContent, ""},
		"another object":  {http.StatusOK, `{"status":"ok"}`},
		"some numbers":    {http.StatusOK, `{"stored":1}`},
		"no numbers":      {http.StatusOK, `{"stored":null,"not_kept":null,"refused":null}`},
		"negative":        {http.StatusOK, `{"stored":-1,"not_kept":0,"refused":0}`},
		"texts":           {http.StatusOK, `{"stored":"1","not_kept":"0","refused":"0"}`},
		"list":            {http.StatusOK, `[{"stored":1,"not_kept":0,"refused":0}]`},
		"null":            {http.StatusOK, `null`},
		"broken off":      {http.StatusOK, `{"stored":1,"not_kept":0,`},
		"more after that": {http.StatusOK, `{"stored":1,"not_kept":0,"refused":0}<html>`},

		"400, web page":       {http.StatusBadRequest, webPage},
		"400, empty":          {http.StatusBadRequest, ""},
		"400, another object": {http.StatusBadRequest, `{"error":"bad_request"}`},
		"413, web page":       {http.StatusRequestEntityTooLarge, webPage},
		"413, empty":          {http.StatusRequestEntityTooLarge, ""},
		"413, another object": {http.StatusRequestEntityTooLarge, `{"message":"too large"}`},

		"400, invalid_request": {http.StatusBadRequest, invalidRequest},
		"413, invalid_request": {http.StatusRequestEntityTooLarge, invalidRequest},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHookFixture(t)
			f.seed()
			f.signIn()
			for range 10 {
				f.calls("make")
			}
			lost := filepath.Join(f.queueDir(), "dropped.json")
			f.answer = always(false, other.status, other.body)
			message, tries := "check the address of AI Studio", 1
			if other.status == http.StatusRequestEntityTooLarge {
				message, tries = "something in front of AI Studio does not take a request of this size", 8 // of 10, 5, 2, 1 and four others alone
			}
			if other.body == invalidRequest { // a proxy can have the same error as Studio
				message, tries = "the request is refused, by AI Studio or by something in front of it", 8
			}
			for i := range 3 {
				err := f.sync()
				require.ErrorContains(t, err, message)
				assert.NotContains(t, err.Error(), "html", "nothing of the answer is shown")
				assert.Equal(t, (i+1)*tries, f.uploads, "a sync does not go on")
			}
			f.answer = nil
			require.NoError(t, f.sync())
			assert.Len(t, f.stored, 10)
			assert.Empty(t, f.dropped, "none is counted as lost")

			require.NoError(t, os.WriteFile(lost, []byte(`{"":{"id":"0123456789abcdef","count":7}}`), 0o600))
			f.answer = always(false, other.status, other.body)
			require.Error(t, f.sync())
			f.answer = nil
			for range 2 {
				require.NoError(t, f.sync())
			}
			assert.Equal(t, map[string][]int{"ann": {7}}, f.dropped, "once")
		})
	}
}

// TestHook_SmallerUploads: what is in front of Studio takes only small requests.
// All decisions arrive, in parts.
func TestHook_SmallerUploads(t *testing.T) {
	f := newHookFixture(t)
	f.seed()
	f.signIn()
	for range 20 {
		f.calls("make")
	}
	f.answer = func(n int, w http.ResponseWriter) bool {
		if f.sent[n-1] > 3 {
			return always(false, http.StatusRequestEntityTooLarge, webPage)(n, w)
		}
		return true
	}
	require.NoError(t, f.sync())
	assert.Len(t, f.stored, 20)
	uploads := f.uploads
	require.NoError(t, f.sync())
	assert.Equal(t, uploads, f.uploads, "nothing is left")
}

// TestHook_OneTooLarge: a decision that does not get through even alone is given
// up once others do. Studio gets its number in the same sync, which says so.
func TestHook_OneTooLarge(t *testing.T) {
	f := newHookFixture(t)
	f.seed()
	f.signIn()
	for range 6 {
		f.calls("make")
	}
	queue := filepath.Join(f.queueDir(), "queue.jsonl")
	raw, err := os.ReadFile(queue)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(queue, append([]byte(fmt.Sprintf(`{"id":"%016d","decided_at":"2026-01-02T03:04:05Z","session_id":"%s","tool_kind":"shell"}`+"\n", 1, strings.Repeat("s", 4000))), raw...), 0o600))
	f.answer = func(n int, w http.ResponseWriter) bool {
		if f.size > 3000 {
			return always(false, http.StatusRequestEntityTooLarge, webPage)(n, w)
		}
		return true
	}
	f.waited = nil
	require.ErrorContains(t, f.sync(), "decisions are given up: 1, which are refused also on their own")
	assert.Len(t, f.stored, 6)
	assert.Equal(t, map[string][]int{"ann": {1}}, f.dropped)
	assert.Less(t, len(f.waited), len(f.sent), "no pause after what Studio did not get")
	uploads := f.uploads
	require.NoError(t, f.sync())
	assert.Equal(t, uploads, f.uploads, "nothing is left")
}

// TestHook_Refused: of a batch that is refused, only the decision that is refused
// on its own is given up. Studio gets its number in the same sync, which says so.
func TestHook_Refused(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge} {
		f := newHookFixture(t)
		f.seed()
		f.signIn()
		for range 5 {
			f.calls("make")
		}
		single := 0
		f.answer = func(n int, w http.ResponseWriter) bool {
			if f.sent[n-1] == 1 {
				single++
			}
			if f.sent[n-1] > 1 || single == 1 {
				return always(false, status, invalidRequest)(n, w)
			}
			return true
		}
		require.ErrorContains(t, f.sync(), "decisions are given up: 1, which are refused also on their own")
		assert.Len(t, f.stored, 4, status)
		assert.Equal(t, map[string][]int{"ann": {1}}, f.dropped)
		uploads := f.uploads
		require.NoError(t, f.sync())
		assert.Equal(t, uploads, f.uploads, "nothing is left")
	}
}

// TestHook_StudioResult: every result that AI Studio gives counts, so that no
// decision is sent for ever.
func TestHook_StudioResult(t *testing.T) {
	for name, body := range map[string]string{
		"stored":            `{"stored":1,"not_kept":0,"refused":0}`,
		"had it already":    `{"stored":0,"not_kept":0,"refused":0}`,
		"too old":           `{"stored":0,"not_kept":1,"refused":0}`,
		"refused":           `{"stored":0,"not_kept":0,"refused":1}`,
		"of a later Studio": `{"stored":1,"not_kept":0,"refused":0,"more":{"a":1}}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newHookFixture(t)
			f.seed()
			f.signIn()
			f.calls("make")
			f.answer = always(true, http.StatusOK, body)
			for range 2 {
				require.NoError(t, f.sync())
			}
			assert.Equal(t, 1, f.uploads)
		})
	}
}

const largeDecision = `{"id":"%016d","decided_at":"2026-01-02T03:04:05Z","session_id":"%s","tool_kind":"shell"}` + "\n"

// TestHook_FullQueue: the hook only adds to a full queue, since it can be ended
// at any moment. It starts a sync, which makes room if nothing could be uploaded,
// also when nobody is signed in.
func TestHook_FullQueue(t *testing.T) {
	f := newHookFixture(t)
	f.seed()
	f.signIn()
	require.NoError(t, f.sync())
	f.now = f.now.Add(syncPause + time.Second)
	f.started = nil
	f.calls("make")
	assert.Empty(t, f.started, "the last sync is not long ago")
	queue := filepath.Join(f.queueDir(), "queue.jsonl")
	var lines strings.Builder
	made := 0
	for ; lines.Len() <= 4<<20; made++ {
		fmt.Fprintf(&lines, largeDecision, made, strings.Repeat("s", 4000))
	}
	require.NoError(t, os.WriteFile(queue, []byte(lines.String()), 0o600))

	f.calls("make")
	raw, err := os.ReadFile(queue)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(raw), lines.String()), "the hook does not rewrite it")
	assert.Greater(t, len(raw), lines.Len())
	assert.Len(t, f.started, 1, "a sync is due")
	code, _, errOut := f.run("", "logout", "--agent", "codex", "--studio", f.studio.URL)
	require.Zero(t, code, errOut)
	require.Error(t, f.sync(), "nobody is signed in")
	info, err := os.Stat(queue)
	require.NoError(t, err)
	assert.Less(t, info.Size(), int64(4<<20))
	f.started = nil
	f.calls("make")
	assert.Empty(t, f.started, "not for each call")

	f.signIn()
	require.NoError(t, f.sync())
	require.Len(t, f.dropped["ann"], 1)
	assert.Equal(t, made+2, len(f.stored)+f.dropped["ann"][0], "stored, or counted as lost")
}

// TestHook_NotStudioForDays: the queue keeps its limit when nothing is stored
// for long. What does not fit is counted, and Studio gets the rest and the count.
func TestHook_NotStudioForDays(t *testing.T) {
	const limit = hook.QueueLimit // and that of what is on its way
	f := newHookFixture(t)
	f.seed()
	f.signIn()
	f.calls("make") // for the file, which fill replaces
	dir, made := f.queueDir(), 0
	long := strings.Repeat("s", 4000) // a few large ones are as full, and faster
	fill := func() {                  // replaces the queue
		var lines strings.Builder
		for lines.Len() < limit-4200 {
			fmt.Fprintf(&lines, largeDecision, made, long)
			made++
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, "queue.jsonl"), []byte(lines.String()), 0o600))
	}
	size := func(file string) int64 {
		info, err := os.Stat(filepath.Join(dir, file))
		require.NoError(t, err)
		return info.Size()
	}
	f.answer = always(false, http.StatusOK, webPage)
	fill()
	require.Error(t, f.sync())
	fill() // while those are on their way
	sending := size("sending.jsonl")
	for range 5 {
		for range 10 {
			f.calls("make")
			made++
		}
		require.Error(t, f.sync())
		assert.LessOrEqual(t, size("queue.jsonl"), int64(limit))
		assert.Equal(t, sending, size("sending.jsonl"))
	}
	assert.Equal(t, 6, f.uploads, "one try for each sync")

	f.answer = nil
	require.NoError(t, f.sync())
	require.Len(t, f.dropped["ann"], 1)
	assert.Positive(t, f.dropped["ann"][0])
	assert.Equal(t, made, len(f.stored)+f.dropped["ann"][0], "stored, or counted as lost")
}
