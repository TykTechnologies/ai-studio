package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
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

// as returns an app whose requests to Studio are only ever those of one login
// (login.Manager.As): they fail with login.ErrOtherLogin once it is replaced.
func (a *app) as(id string) *app {
	only := *a
	only.logins = a.logins.As(id)
	return &only
}

// maxAnswer is the most that is read of an answer.
const maxAnswer = 2 << 20

// errTokenRefused: Studio does not take the token, although it has not expired.
var errTokenRefused = errors.New("AI Studio does not accept the sign-in any more")

// get asks Studio, as the signed-in agent t, for path under /x/{agent}. Its
// errors are those of login.Manager.Token, and errTokenRefused. The answer has
// its own time, because a refresh can outlast that of the token.
func (a *app) get(ctx context.Context, t cliflags.Target, path, etag string, tokenTimeout, timeout time.Duration) (*answer, error) {
	return a.ask(ctx, t, http.MethodGet, path, etag, nil, tokenTimeout, timeout)
}

// post is get for sending body, which is JSON. Its errors are also errBusy,
// errRefused and errTooLarge.
func (a *app) post(ctx context.Context, t cliflags.Target, path string, body []byte, tokenTimeout, timeout time.Duration) (*answer, error) {
	return a.ask(ctx, t, http.MethodPost, path, "", body, tokenTimeout, timeout)
}

// errBusy is a 429: what was sent was not stored, and can be sent again later.
type errBusy struct{ after time.Duration }

func (e errBusy) Error() string { return "AI Studio is busy" }

// errRefused is a 400 or 413 to a post with the error invalid_request: the same
// body gets the same answer. Studio has that one, but so can a sign-in proxy in
// front of it.
var errRefused = errors.New("the request is refused, by AI Studio or by something in front of it")

// errTooLarge is any other 413 to a post, which a smaller body may not get.
var errTooLarge = errors.New("something in front of AI Studio does not take a request of this size")

func (a *app) ask(ctx context.Context, t cliflags.Target, method, path, etag string, body []byte, tokenTimeout, timeout time.Duration) (*answer, error) {
	tokenCtx, cancel := context.WithTimeout(ctx, tokenTimeout)
	defer cancel()
	token, err := a.logins.Token(tokenCtx, t, 0)
	if err != nil {
		return nil, err
	}
	ctx, cancel = context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, t.Studio+"/x/"+t.Agent+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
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
	got, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return nil, unavailable("the answer broke off")
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusNoContent:
		return &answer{res.StatusCode, res.Header.Get("ETag"), got}, nil
	case http.StatusNotModified:
		if etag != "" {
			return &answer{status: res.StatusCode, etag: etag}, nil
		}
	}

	var refused struct {
		Error       any    `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(got, &refused)
	why, detail := oneLine(refused.Description), oneLine(res.Status)
	if why != "" {
		detail += ": " + why
	}
	switch {
	case method == http.MethodPost && res.StatusCode == http.StatusTooManyRequests:
		seconds, _ := strconv.Atoi(res.Header.Get("Retry-After")) // the nearest int if it is out of range
		return nil, fmt.Errorf("%w: %w", login.ErrUnavailable, errBusy{time.Duration(min(max(seconds, 1), int(syncTimeout/time.Second))) * time.Second})
	case method == http.MethodPost && refused.Error == "invalid_request" && (res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusRequestEntityTooLarge):
		return nil, fmt.Errorf("%w: %s", errRefused, detail)
	case method == http.MethodPost && res.StatusCode == http.StatusRequestEntityTooLarge:
		return nil, fmt.Errorf("%w: %s", errTooLarge, detail)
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
