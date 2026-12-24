package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/cliflags"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/login"
)

// answer is what Studio said: 200, 204, or 304 to a request with an ETag.
type answer struct {
	status int
	etag   string
	body   []byte
}

// maxAnswer is the most that is read of an answer.
const maxAnswer = 2 << 20

// errTokenRefused: Studio does not take the token, although it has not expired.
var errTokenRefused = errors.New("AI Studio does not accept the sign-in any more")

// get asks Studio, as the signed-in agent t, for path under /x/{agent}. Its
// errors are those of login.Manager.Token, and errTokenRefused. The answer has
// its own time, because a refresh can outlast that of the token.
func (a *app) get(ctx context.Context, t cliflags.Target, path, etag string, tokenTimeout, timeout time.Duration) (*answer, error) {
	tokenCtx, cancel := context.WithTimeout(ctx, tokenTimeout)
	defer cancel()
	token, err := a.logins.Token(tokenCtx, t, 0)
	if err != nil {
		return nil, err
	}
	ctx, cancel = context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.Studio+"/x/"+t.Agent+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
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
		return nil, unavailable(oneLine(err.Error()))
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return nil, unavailable("the answer broke off")
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusNoContent:
		return &answer{res.StatusCode, res.Header.Get("ETag"), body}, nil
	case http.StatusNotModified:
		if etag != "" {
			return &answer{status: res.StatusCode, etag: etag}, nil
		}
	}

	var refused struct {
		Error       any    `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &refused)
	why, detail := oneLine(refused.Description), oneLine(res.Status)
	if why != "" {
		detail += ": " + why
	}
	switch {
	case res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests:
		return nil, unavailable(detail)
	case res.StatusCode == http.StatusUnauthorized && refused.Error == "invalid_token":
		return nil, fmt.Errorf("%w. Run: %s", errTokenRefused, t.Command("login"))
	case why != "" && refused.Error == "policy_not_servable":
		return nil, errors.New(why)
	case why != "" && refused.Error == "project_required":
		return nil, fmt.Errorf("%s To sign in, run: %s", why, t.Command("login"))
	case why == "":
		detail += "; check the address of AI Studio"
	}
	return nil, fmt.Errorf("%w: %s", login.ErrUnexpected, detail)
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

// printable makes a file from Studio fit to be printed, with its lines.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) || r == '\n' || r == '\t' {
			return r
		}
		return ' '
	}, s)
}
