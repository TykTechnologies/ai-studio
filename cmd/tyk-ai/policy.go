package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/cliflags"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/httpx"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/login"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/userdir"
)

const (
	policyAgent = "claude-code"
	// policyMaxAge is how long a copy of the policy counts after Studio last
	// confirmed it.
	policyMaxAge = 7 * 24 * time.Hour
	// With such a copy, getting a token and getting the policy may each take
	// policyTimeout. Without one it is httpx.Timeout and policyLastTimeout. A
	// refresh that was sent can take 15 seconds more. That is 29 seconds in all;
	// the docs give the policy helper 45 (timeoutMs).
	policyTimeout     = 3 * time.Second
	policyLastTimeout = 4 * time.Second
	// policyMaxOutput is the most Claude Code reads from a policy helper.
	policyMaxOutput = 1 << 20

	// policyHelperName is the name under which this program runs as a policy
	// helper, which gets no arguments.
	policyHelperName = "tyk-ai-policy"
)

// policyAnswer is what Studio answers (api.PolicyHelperResponse).
type policyAnswer struct {
	Settings json.RawMessage `json:"settings"`
	Warnings []struct {
		Field   string `json:"field"`
		Message string `json:"message"`
	} `json:"warnings,omitempty"`
}

func (p policyAnswer) valid() bool {
	return json.Valid(p.Settings) && bytes.HasPrefix(bytes.TrimSpace(p.Settings), []byte("{"))
}

// policyCopy is the last policy of a login, for when Studio is unavailable.
type policyCopy struct {
	// Login is the ID of the login it was fetched with. Another user or
	// project has another one.
	Login string `json:"login"`
	// Confirmed is when Studio last said that it is the current policy.
	Confirmed time.Time    `json:"confirmed"`
	ETag      string       `json:"etag"`
	Policy    policyAnswer `json:"policy"`
}

// runPolicy prints the policy in force in the form of a Claude Code policy
// helper. When it fails, Claude Code does not start.
// https://code.claude.com/docs/en/settings-reference#policyhelper
func runPolicy(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
	f := cliflags.Register(fs)
	if err := fs.Set("agent", policyAgent); err != nil {
		return err
	}
	fs.Lookup("agent").DefValue = policyAgent
	if err := parse(fs, args); err != nil {
		return err
	}
	t, err := f.Target()
	if err != nil {
		return err
	}
	if t.Agent != policyAgent {
		return fmt.Errorf("policy is for --agent %s only", policyAgent)
	}
	return a.policy(ctx, t)
}

// isPolicyHelper reports whether program, a path, is this one under the name
// policyHelperName.
func isPolicyHelper(program string) bool {
	name := filepath.Base(program)
	if ext := filepath.Ext(name); strings.EqualFold(ext, ".exe") {
		name = strings.TrimSuffix(name, ext)
	}
	return strings.EqualFold(name, policyHelperName)
}

// runPolicyHelper is run for the program under the name policyHelperName. exe
// is the program's own path, without symbolic links. The file next to it is
// the only source of the Studio address: whoever installs the program decides
// where the policy comes from.
func runPolicyHelper(ctx context.Context, a *app, exe string, args []string) int {
	err := func() error {
		if slices.Equal(args, syncArgs(policyAgent)) {
			return a.sync(ctx, policyAgent) // started by itself, in the background
		}
		if len(args) > 0 {
			return errors.New("it takes no arguments; to try a policy by hand, use tyk-ai policy")
		}
		studio, err := helperStudio(filepath.Join(filepath.Dir(exe), policyHelperName+".json"))
		if err != nil {
			return err
		}
		return a.policy(ctx, cliflags.Target{Agent: policyAgent, Studio: studio})
	}()
	if err != nil {
		fmt.Fprintf(a.stderr, "%s: %v\n", policyHelperName, err)
		return 1
	}
	return 0
}

// helperStudio reads the Studio address for the policy helper from path.
func helperStudio(path string) (string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf(`%s is missing. Your administrator installs it, with {"studio": "https://studio.example.com"}`, path)
	}
	if err != nil {
		return "", err
	}
	var conf struct {
		Studio string `json:"studio"`
	}
	// Some editors on Windows put a byte order mark first.
	if err := json.Unmarshal(bytes.TrimPrefix(b, []byte("\ufeff")), &conf); err != nil {
		return "", fmt.Errorf("%s is not valid: %w", path, err)
	}
	studio, err := cliflags.StudioFrom(`"studio"`, conf.Studio)
	if err != nil {
		return "", fmt.Errorf("%s is not valid: %w", path, err)
	}
	return studio, nil
}

func (a *app) policy(ctx context.Context, t cliflags.Target) error {
	defer a.syncRules(t)
	// The ID is read before the token. If the user signs in again in between,
	// the copy is saved for the earlier login, and never used.
	t, id, err := a.logins.Login(t)
	if err != nil {
		return err
	}
	path := filepath.Join(a.logins.Dir.Policies(userdir.Key(t.Agent, t.Studio)), "policy.json")
	saved, noCopy := readPolicyCopy(path, id, a.logins.Now())
	answer, etag, err := a.fetchPolicy(ctx, t, saved)
	switch {
	case err != nil && ctx.Err() != nil: // it says nothing about Studio
		return errors.New("interrupted")
	case errors.Is(err, login.ErrUnavailable):
		if saved == nil {
			return fmt.Errorf("%w; %w", err, noCopy)
		}
		a.logins.Message(fmt.Sprintf("Warning: %v. Using the policy of %s.", err, saved.Confirmed.Local().Format(time.DateTime)))
		answer = &saved.Policy
		id = "" // it is saved already
	case errors.Is(err, errTokenRefused):
		a.removePolicyCopy(path)
		return err
	case err != nil:
		return err
	case answer == nil:
		a.removePolicyCopy(path)
	}
	out, err := policyOutput(answer)
	if err != nil {
		return err
	}
	if answer != nil && id != "" {
		b, err := plainJSON(policyCopy{Login: id, Confirmed: a.logins.Now(), ETag: etag, Policy: *answer})
		if err == nil {
			err = userdir.WriteFile(path, b)
		}
		if err != nil {
			a.logins.Message(fmt.Sprintf("Warning: the policy could not be saved for when AI Studio is unavailable: %v.", err))
		}
	}
	if answer != nil {
		for _, w := range answer.Warnings {
			text := w.Message
			if w.Field != "" { // without one, it is about the whole policy
				text = w.Field + ": " + text
			}
			a.logins.Message("Warning: " + oneLine(text))
		}
	}
	_, err = a.stdout.Write(out)
	return err
}

func (a *app) removePolicyCopy(path string) {
	if err := userdir.Remove(path); err != nil {
		a.logins.Message(fmt.Sprintf("Warning: an old copy of the policy could not be deleted: %v.", err))
	}
}

// policyOutput is what the client reads for p, or for nil that there is no
// policy: it then takes its settings from elsewhere.
func policyOutput(p *policyAnswer) ([]byte, error) {
	var out struct {
		ManagedSettings json.RawMessage `json:"managedSettings,omitempty"`
	}
	if p != nil {
		out.ManagedSettings = p.Settings
	}
	b, err := plainJSON(out)
	if err == nil && len(b) > policyMaxOutput {
		err = errors.New("the policy is too large for Claude Code, which reads at most 1 MiB")
	}
	return b, err
}

// plainJSON is json.Marshal without the escapes for HTML, which would make a
// policy longer, and with a newline.
func plainJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return b.Bytes(), err
}

// readPolicyCopy returns the copy at path if it counts for the login id now,
// or why there is none.
func readPolicyCopy(path, id string, now time.Time) (*policyCopy, error) {
	none := errors.New("there is no saved policy for this sign-in")
	b, err := userdir.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, none
	}
	if err != nil {
		return nil, fmt.Errorf("the saved policy cannot be read: %w", err)
	}
	var c policyCopy
	if json.Unmarshal(b, &c) != nil || !c.Policy.valid() {
		return nil, errors.New("the saved policy is damaged")
	}
	if id == "" || c.Login != id {
		return nil, none
	}
	switch age := now.Sub(c.Confirmed); {
	case age < 0:
		return nil, errors.New("the saved policy has a time in the future; check this machine's clock")
	case age > policyMaxAge:
		return nil, fmt.Errorf("the saved policy is from %s, and it counts for %d days", c.Confirmed.Local().Format(time.DateOnly), policyMaxAge/(24*time.Hour))
	}
	return &c, nil
}

// fetchPolicy asks Studio for the policy in force: nil when none is assigned,
// that of saved when it has not changed. The error is login.ErrUnavailable
// only when a copy may be used instead.
func (a *app) fetchPolicy(ctx context.Context, t cliflags.Target, saved *policyCopy) (*policyAnswer, string, error) {
	etag, tokenTimeout, timeout := "", httpx.Timeout, policyLastTimeout
	if saved != nil {
		etag, tokenTimeout, timeout = saved.ETag, policyTimeout, policyTimeout
	}
	res, err := a.get(ctx, t, "/policy", etag, tokenTimeout, timeout)
	switch {
	case err != nil:
		return nil, "", err
	case res.status == http.StatusNoContent:
		return nil, "", nil
	case res.status == http.StatusNotModified:
		return &saved.Policy, saved.ETag, nil
	}
	var p policyAnswer
	if json.Unmarshal(res.body, &p) != nil || !p.valid() {
		return nil, "", fmt.Errorf("%w: 200, but no policy; check the address of AI Studio", login.ErrUnexpected)
	}
	return &p, res.etag, nil
}
