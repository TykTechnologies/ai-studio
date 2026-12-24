package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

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
	// refresh that was sent can take 15 seconds more, and all of it has to stay
	// below the 30 seconds (timeoutMs) that the policy helper is given.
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
			a.logins.Message(strings.TrimSpace("Warning: " + oneLine(w.Field+": "+w.Message)))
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

// errTokenRefused: Studio does not take the token, although it has not expired.
var errTokenRefused = errors.New("AI Studio does not accept the sign-in any more")

// fetchPolicy asks Studio for the policy in force: nil when none is assigned,
// that of saved when it has not changed. The error is login.ErrUnavailable
// only when a copy may be used instead.
func (a *app) fetchPolicy(ctx context.Context, t cliflags.Target, saved *policyCopy) (*policyAnswer, string, error) {
	tokenTimeout, timeout := httpx.Timeout, policyLastTimeout
	if saved != nil {
		tokenTimeout, timeout = policyTimeout, policyTimeout
	}
	tokenCtx, cancel := context.WithTimeout(ctx, tokenTimeout)
	defer cancel()
	token, err := a.logins.Token(tokenCtx, t, 0)
	if err != nil {
		return nil, "", err
	}
	// The policy has its own time: a refresh can outlast that of the token.
	ctx, cancel = context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.Studio+"/x/"+t.Agent+"/policy", nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if saved != nil {
		req.Header.Set("If-None-Match", saved.ETag)
	}
	unavailable := func(detail string) error { return fmt.Errorf("%w: %s", login.ErrUnavailable, detail) }
	res, err := a.logins.HTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			err = errors.New("no answer in time")
		}
		return nil, "", unavailable(oneLine(err.Error()))
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 2*policyMaxOutput))
	if err != nil {
		return nil, "", unavailable("the answer broke off")
	}

	var refused struct {
		Error       any    `json:"error"`
		Description string `json:"error_description"`
	}
	detail := oneLine(res.Status)
	if res.StatusCode >= 400 {
		_ = json.Unmarshal(body, &refused)
		if d := oneLine(refused.Description); d != "" {
			detail += ": " + d
		}
	}
	switch {
	case res.StatusCode == http.StatusOK:
		var p policyAnswer
		if json.Unmarshal(body, &p) != nil || !p.valid() {
			return nil, "", fmt.Errorf("%w: 200, but no policy; check the address of AI Studio", login.ErrUnexpected)
		}
		return &p, res.Header.Get("ETag"), nil
	case res.StatusCode == http.StatusNoContent:
		return nil, "", nil
	case res.StatusCode == http.StatusNotModified && saved != nil:
		return &saved.Policy, saved.ETag, nil
	case res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests:
		return nil, "", unavailable(detail)
	case res.StatusCode == http.StatusUnauthorized && refused.Error == "invalid_token":
		return nil, "", fmt.Errorf("%w. Run: %s", errTokenRefused, t.Command("login"))
	case refused.Error == "policy_not_servable":
		return nil, "", errors.New(oneLine(refused.Description))
	case refused.Description == "":
		detail += "; check the address of AI Studio"
	}
	return nil, "", fmt.Errorf("%w: %s", login.ErrUnexpected, detail)
}

// oneLine keeps a server's text from writing to the terminal's controls.
func oneLine(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, s))
}
