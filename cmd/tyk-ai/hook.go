package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/cliflags"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/hook"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/httpx"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/login"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/userdir"
)

const (
	// recordTime is how long saving a decision may take, after the answer.
	recordTime = 200 * time.Millisecond
	// syncEvery is how old the rules get before a tool call has them fetched
	// again, and syncPause how long nothing is tried after a try.
	syncEvery = time.Hour
	syncPause = 5 * time.Minute
	// syncSpread is the most that an upload waits, so that not all machines of
	// a company send at the same time in the morning.
	syncSpread = time.Minute
	// syncTimeout is the most for all of a sync, with waiting for Studio's
	// limit of uploads.
	syncTimeout = 15 * time.Minute
	// roomTime is the most that a sync takes for making room in a full queue.
	roomTime = time.Minute
	// Studio takes 3,000 decisions and 60 uploads a minute from a user. After
	// each upload there is a pause, which keeps a backlog at two thirds of the
	// one and half of the other.
	decisionPause = time.Minute / 2000
	uploadPause   = 2 * time.Second
	// uploadTurn is how often a sync looks whether the one of another agent
	// has ended.
	uploadTurn = 5 * time.Second
)

// runHook is the hook of an agent. It must not end with exit code 2 unless it
// denies the call: that is what clients take it for.
func runHook(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
	sync := fs.Bool("sync", false, "fetch the tool rules and upload the decisions, instead of deciding")
	failClosed := fs.Bool("fail-closed", false, "deny a call that cannot be read or checked at all, for Grok Build's desktop app")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: tyk-ai hook [flags] <%s>\n\nThe agent runs it, with the event on standard input.\n\n", strings.Join(hook.Agents, "|"))
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return err
	} else if err != nil && *failClosed {
		return exitCode(denyUnchecked(err, a.stdout, a.stderr))
	} else if err != nil {
		return exitCode(hook.ExitFailed)
	}
	agent := fs.Arg(0)
	if fs.NArg() != 1 || !slices.Contains(hook.Agents, agent) {
		return fmt.Errorf("hook needs one agent: %s", strings.Join(hook.Agents, ", "))
	}
	if *sync {
		return a.sync(ctx, agent)
	}
	if code := a.hook(ctx, agent, *failClosed); code != hook.ExitOK {
		return exitCode(code)
	}
	return nil
}

// denyUnchecked is the answer with --fail-closed if the hook cannot start.
func denyUnchecked(why error, stdout, stderr io.Writer) int {
	return hook.Answer(hook.GrokBuild, hook.Result{FailClosed: true, Err: why}, stdout, stderr)
}

// cannotStart ends a command line that cannot be run because of err.
func cannotStart(args []string, err error, stdout, stderr io.Writer) int {
	if len(args) > 1 && args[0] == "hook" && args[1] == "--fail-closed" {
		return denyUnchecked(err, stdout, stderr)
	}
	fmt.Fprintln(stderr, "tyk-ai:", err)
	return 1
}

func (a *app) seedFor(agent string) string { return a.seedPath(hook.AgentType(agent)) }

func (a *app) rulesDir(agent, studio string) string {
	return a.logins.Dir.Rules(userdir.Key(agent, studio))
}

// cache is the rules that Studio served to the login there is now. If that cannot be
// read, none count.
func (a *app) cache(agent, studio string) hook.Cache {
	_, id, _ := a.logins.Login(cliflags.Target{Agent: agent, Studio: studio})
	return hook.Cache{Dir: a.rulesDir(agent, studio), Login: id}
}

func (a *app) hook(ctx context.Context, agent string, failClosed bool) int {
	r := hook.Check(hook.Options{Agent: agent, In: a.stdin, SeedPath: a.seedFor(agent), Now: a.logins.Now, Deadline: a.started.Add(hook.Budget),
		Cache: func(studio string) hook.Cache { return a.cache(agent, studio) }})
	r.FailClosed = failClosed
	code := hook.Answer(agent, r, a.stdout, a.stderr)
	if r.Seed == nil {
		return code
	}
	// The client has its answer. What follows must not keep it waiting, so it
	// has its own time, also when a disk does not answer.
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		a.after(ctx, agent, r)
	}()
	select {
	case <-done:
	case <-time.After(recordTime + 100*time.Millisecond):
	}
	return code
}

// after is what the hook does once the client has its answer.
func (a *app) after(ctx context.Context, agent string, r hook.Result) {
	dir := a.rulesDir(agent, r.Seed.Studio)
	t, id, user, err := a.logins.LoginUser(cliflags.Target{Agent: agent, Studio: r.Seed.Studio})
	if errors.Is(err, login.ErrNotLoggedIn) {
		if r.Event.SessionStart {
			hook.Greet(r.Event, "The tool rules of your company cannot be updated, because this agent is not signed in to AI Studio. Run: "+t.Command("login"), a.stdout, a.stderr)
		}
		err = nil
	} else if err == nil && r.Event.SessionStart {
		_ = a.reportWorkingCopy(t, id, &r.Event)
	}
	if r.Decision != nil {
		ctx, cancel := context.WithTimeout(ctx, recordTime)
		defer cancel()
		if err == nil { // else it is not known whose it is
			err = hook.Queue{Dir: dir, Login: id, User: user}.Add(ctx, r.Decision)
		}
		if err != nil {
			fmt.Fprintln(a.stderr, "tyk-ai: the decision could not be saved:", err)
		}
	}
	if r.Event.SessionStart || a.syncDue(dir, hook.Queue{Dir: dir}.Full()) {
		_ = a.background(syncArgs(agent)...) // it is tried again
	}
}

// syncArgs are the arguments with which this program fetches the rules in the
// background. The policy helper, a copy with another name, takes them too.
func syncArgs(agent string) []string { return []string{"hook", "--sync", agent} }

// syncRules has the tool rules of a login fetched, if this machine has any.
func (a *app) syncRules(t cliflags.Target) {
	if !slices.Contains(hook.Agents, t.Agent) || a.seedPath == nil {
		return
	}
	if _, err := os.Stat(a.seedFor(t.Agent)); err == nil {
		if t, id, err := a.logins.Login(t); err == nil {
			_ = hook.Cache{Dir: a.rulesDir(t.Agent, t.Studio), Login: id}.DropOther() // it does not count anyway
		}
		_ = a.background(syncArgs(t.Agent)...)
	}
}

// dropRules deletes the tool rules of a login that is gone: they were those of
// its user. Those that the machine pack installed apply until the next sign-in.
func (a *app) dropRules(t cliflags.Target) error {
	if t.Studio == "" || !slices.Contains(hook.Agents, t.Agent) {
		return nil
	}
	if _, _, err := a.logins.Login(t); !errors.Is(err, login.ErrNotLoggedIn) {
		return nil // it is still there
	}
	if err := (hook.Cache{Dir: a.rulesDir(t.Agent, t.Studio)}).Drop(); err != nil {
		return fmt.Errorf("the tool rules of this sign-in could not be deleted here: %w", err)
	}
	return nil
}

// syncDue reports whether the last sync is too long ago, or the last try if the
// queue is full. The times are those of two empty files.
func (a *app) syncDue(dir string, full bool) bool {
	now := a.logins.Now()
	within := func(file string, d time.Duration) bool {
		info, err := os.Stat(filepath.Join(dir, file))
		age := time.Duration(0)
		if err == nil {
			age = now.Sub(info.ModTime())
		}
		return err == nil && age < d && age > -d // else the clock was turned back
	}
	return (full || !within("synced", syncEvery)) && !within("tried", syncPause)
}

func (a *app) mark(dir, file string) error {
	path := filepath.Join(dir, file)
	if err := userdir.WriteFile(path, nil); err != nil {
		return err
	}
	now := a.logins.Now()
	return os.Chtimes(path, now, now)
}

// sync fetches the rules and uploads the decisions. It runs in the background,
// so its messages are for someone who runs it to see what is wrong.
func (a *app) sync(ctx context.Context, agent string) (err error) {
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	seed, err := hook.ReadSeed(a.seedFor(agent), agent)
	if err != nil {
		return err
	}
	t, dir := cliflags.Target{Agent: agent, Studio: seed.Studio}, a.rulesDir(agent, seed.Studio)
	if err := a.mark(dir, "tried"); err != nil {
		return err
	}
	// Last, because what was uploaded needs no room, and also if nothing was. If
	// another sync is at work, it does that at its end.
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), roomTime)
		defer cancel()
		_, roomErr := hook.Alone(ctx, dir, "syncing.lock", func() error { return hook.Queue{Dir: dir}.MakeRoom(ctx) })
		err = errors.Join(err, roomErr)
	}()
	// All of it is for the login there is now, also if another user signs in meanwhile.
	_, id, user, err := a.logins.LoginUser(t)
	if err != nil {
		return err
	}
	a = a.as(id)
	fetchErr := a.fetchRules(ctx, t, seed, hook.Cache{Dir: dir, Login: id})
	if fetchErr == nil {
		if err := a.mark(dir, "synced"); err != nil {
			return err
		}
	} else if errors.Is(fetchErr, login.ErrNotLoggedIn) || errors.Is(fetchErr, login.ErrLoginEnded) || errors.Is(fetchErr, login.ErrOtherLogin) {
		return fetchErr
	}
	// Without new rules too: the decisions can say what is wrong with them. Many
	// sessions can start at once. One of their syncs uploads for all.
	_, err = hook.Alone(ctx, dir, "syncing.lock", func() error {
		if err := a.sleep(ctx, rand.N(syncSpread)); err != nil {
			return err
		}
		for {
			// The limits are those of the user, not of the agent.
			done, err := hook.Alone(ctx, a.logins.Dir.Rules(""), "upload.lock", func() error { return a.upload(ctx, t, hook.Queue{Dir: dir, Login: id, User: user}) })
			if done || err != nil {
				return err
			}
			if err := a.sleep(ctx, uploadTurn); err != nil {
				return err
			}
		}
	})
	return errors.Join(fetchErr, err)
}

func (a *app) fetchRules(ctx context.Context, t cliflags.Target, seed *hook.Seed, c hook.Cache) error {
	etag := c.ETag(seed, a.logins.Now())
	res, err := a.get(ctx, t, "/tool-rules/bundle", etag, httpx.Timeout, httpx.Timeout)
	switch {
	case err != nil:
		return err
	case a.replaced(t, c.Login): // the rules of the next one may be there already
		return login.ErrOtherLogin
	case res.status == http.StatusNotModified:
		return nil
	case res.status != http.StatusOK:
		return fmt.Errorf("%w: no tool rules", login.ErrUnexpected)
	}
	if err := c.Save(seed, res.body, res.etag, a.logins.Now()); err != nil {
		return err
	}
	return a.dropRules(t) // if the user signed out in the meantime
}

// replaced reports whether there is another login now than the one with this ID.
func (a *app) replaced(t cliflags.Target, id string) bool {
	_, now, err := a.logins.Login(t)
	return err == nil && now != id
}

// isUploadResult reports whether body is what Studio answers once it has dealt
// with an upload (toolrules.Result): an object with at least its three numbers.
// Something else can answer 200 in its place, such as a proxy, or an older Studio
// with its web page. Then nothing was stored.
func isUploadResult(body []byte) bool {
	var r struct {
		Stored  *uint `json:"stored"`
		NotKept *uint `json:"not_kept"`
		Refused *uint `json:"refused"`
	}
	return json.Unmarshal(body, &r) == nil && r.Stored != nil && r.NotKept != nil && r.Refused != nil
}

func (a *app) upload(ctx context.Context, t cliflags.Target, q hook.Queue) error {
	send := func(ctx context.Context, body any, size int) error {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		for {
			res, err := a.post(ctx, t, "/tool-rules/decisions", raw, httpx.Timeout, 3*httpx.Timeout)
			if err == nil && !isUploadResult(res.body) {
				err = fmt.Errorf("%w: %d, but not the result of an upload; check the address of AI Studio", login.ErrUnexpected, res.status)
			}
			var busy errBusy
			switch {
			case errors.As(err, &busy):
				// Not all at the same moment.
				if err := a.sleep(ctx, busy.after+rand.N(busy.after/2+time.Second)); err != nil {
					return err
				}
				continue
			case errors.Is(err, errRefused):
				err = fmt.Errorf("%w: %w", hook.ErrRefused, err)
			case errors.Is(err, errTooLarge):
				return fmt.Errorf("%w: %w", hook.ErrRefused, err) // Studio did not get it, so it needs no pause
			case err != nil:
				return err
			}
			if err := a.sleep(ctx, max(uploadPause, time.Duration(size)*decisionPause)); err != nil {
				return err
			}
			return err
		}
	}
	type batch struct {
		Decisions []hook.Decision `json:"decisions"`
		Dropped   *hook.Dropped   `json:"dropped,omitempty"`
	}
	err := q.Send(ctx, func(ctx context.Context, d []hook.Decision) error { return send(ctx, batch{Decisions: d}, len(d)) })
	if err != nil && !errors.Is(err, hook.ErrGivenUp) {
		return err
	}
	return errors.Join(err, q.SendDropped(ctx, func(ctx context.Context, d hook.Dropped) error {
		return send(ctx, batch{Decisions: []hook.Decision{}, Dropped: &d}, 1)
	}))
}

// sleep waits for d, or until ctx ends.
func (a *app) sleep(ctx context.Context, d time.Duration) error {
	if a.wait != nil {
		return a.wait(ctx, d)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
