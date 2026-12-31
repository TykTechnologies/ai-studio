package vendorusage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
)

const (
	requestTimeout = time.Minute
	// fileTimeout is for a file, which can be much larger.
	fileTimeout = 10 * time.Minute
	maxAttempts = 4
	// maxWait is the longest that a run waits before it asks again.
	maxWait = 2 * time.Minute
	// maxAnswer is the largest answer that is read, except a file.
	maxAnswer = 64 << 20
	maxReason = 200
)

// Account is what a run needs to read a vendor's API.
type Account struct {
	Key    string
	Config map[string]string
	URL    string // of the API, without a slash at the end

	// users are the email addresses by the vendor's id, once a run has read them.
	users map[string]string
	// seats are GitHub's, nil until a run has read them.
	seats *[]copilotSeat

	interval time.Duration
	last     time.Time
	wait     func(context.Context, time.Duration) error // except in tests, wait
}

func newAccount(v Vendor, key string, config map[string]string) *Account {
	return &Account{Key: key, Config: config, URL: v.URL, interval: v.Interval}
}

// StatusError is an answer other than 2xx. Reason is the vendor's, without
// anything that looks like a key or an email address.
type StatusError struct {
	Status int
	Reason string
}

func (e *StatusError) Error() string {
	out := fmt.Sprintf("status %d", e.Status)
	if e.Reason != "" {
		out += ": " + e.Reason
	}
	return out
}

// Do sends a request without following a redirect, which would get the key too,
// and returns the answer's body. It tries again after a 429, a 5xx or a failed
// connection. Its errors name neither the URL nor the key.
func (a *Account) Do(req *http.Request) ([]byte, http.Header, error) {
	return a.do(req, maxAnswer, requestTimeout)
}

// do is Do for an answer of at most this size, with this time for each attempt.
func (a *Account) do(req *http.Request, most int, timeout time.Duration) ([]byte, http.Header, error) {
	client := netguard.Exemption{}.HTTPClient(timeout)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	pause := a.wait
	if pause == nil {
		pause = wait
	}
	ctx := req.Context()
	for attempt := 1; ; attempt++ {
		if left := a.interval - time.Since(a.last); left > 0 {
			if err := pause(ctx, left); err != nil {
				return nil, nil, err
			}
		}
		if attempt > 1 && req.GetBody != nil {
			body, err := req.GetBody()
			if err != nil {
				return nil, nil, err
			}
			req.Body = body
		}
		a.last = time.Now()
		body, header, err := a.once(client, req, most)
		if err == nil {
			return body, header, nil
		}
		delay := time.Duration(1<<(2*attempt-1)) * time.Second // 2, 8, 32
		var status *StatusError
		switch _, refused := netguard.Refusal(err); {
		case ctx.Err() != nil:
			return nil, nil, ctx.Err()
		case refused || errors.Is(err, errTooLarge) || errors.Is(err, errEmpty):
			return nil, nil, err
		case errors.As(err, &status) && status.Status != http.StatusTooManyRequests && status.Status < 500:
			return nil, nil, err
		case attempt == maxAttempts:
			return nil, nil, err
		}
		if after, ok := retryAfter(header); ok {
			delay = after
		}
		if delay > maxWait {
			return nil, nil, err
		}
		if err := pause(ctx, delay); err != nil {
			return nil, nil, err
		}
	}
}

var (
	errTooLarge = errors.New("the answer is too large")
	errEmpty    = errors.New("the answer is empty")
)

func (a *Account) once(client *http.Client, req *http.Request, most int) ([]byte, http.Header, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, a.connectionError(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(most)+1))
	switch {
	case err != nil:
		return nil, nil, a.connectionError(err)
	case len(body) > most:
		return nil, nil, errTooLarge
	case resp.StatusCode/100 == 3:
		return nil, nil, &StatusError{Status: resp.StatusCode, Reason: "a redirect, which is not followed"}
	case resp.StatusCode/100 != 2:
		return nil, resp.Header, &StatusError{Status: resp.StatusCode, Reason: a.clean(reason(body))}
	case len(body) == 0 && resp.StatusCode != http.StatusNoContent:
		return nil, nil, errEmpty
	}
	return body, resp.Header, nil
}

// connectionError is err without the URL. A refusal of the upstream policy stays
// one, because it names the setting to change.
func (a *Account) connectionError(err error) error {
	if text, ok := netguard.Refusal(err); ok {
		return fmt.Errorf("the request was not sent: %w", refusal{err: err, text: text})
	}
	var u *url.Error
	if errors.As(err, &u) {
		if u.Timeout() {
			return errors.New("the vendor did not answer in time")
		}
		err = u.Err
	}
	return errors.New("the connection failed: " + a.clean(err.Error()))
}

type refusal struct {
	err  error
	text string
}

func (r refusal) Error() string { return r.text }
func (r refusal) Unwrap() error { return r.err }

// reason is the message in an error answer. Another body, such as a proxy's
// page, is not repeated.
func reason(body []byte) string {
	var nested struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &nested) == nil && nested.Error.Message != "" {
		return nested.Error.Message
	}
	var flat struct {
		Error   any    `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &flat) != nil {
		return ""
	}
	if text, ok := flat.Error.(string); ok && flat.Message == "" {
		return text
	}
	return flat.Message
}

// private is what can be a key or an email address.
var private = regexp.MustCompile(`[^\s"'<>(),;]+@[^\s"'<>(),;]+|\b[A-Za-z]{2,}[-_][A-Za-z0-9*._-]{8,}|[A-Za-z0-9+/=_*-]{24,}`)

func (a *Account) clean(text string) string {
	if a.Key != "" {
		text = strings.ReplaceAll(text, a.Key, "…")
	}
	text = private.ReplaceAllStringFunc(text, func(s string) string {
		if strings.ContainsFunc(s, unicode.IsDigit) || strings.ContainsAny(s, "@*") {
			return "…"
		}
		return s
	})
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " ")
	if runes := []rune(text); len(runes) > maxReason {
		text = string(runes[:maxReason]) + "…"
	}
	return text
}

func retryAfter(h http.Header) (time.Duration, bool) {
	value := h.Get("Retry-After")
	if n, err := strconv.Atoi(value); err == nil && n >= 0 {
		return time.Duration(min(n, 86400)) * time.Second, true
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(time.Until(at), 0), true
	}
	return 0, false
}

func wait(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
