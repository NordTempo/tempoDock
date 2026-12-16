package egress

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

	"github.com/NordTempo/tempoDock/internal/version"
)

// Post sends body as JSON to target with client, which should dial
// through a Guard's Control, and decodes a JSON answer into answer unless
// it is nil. A receiver that answers other than 2xx gives an *Error.
func Post(ctx context.Context, client *http.Client, target string, body []byte, headers map[string]string, answer any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "dock/"+version.Version)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return fmt.Errorf("POST to the channel's URL: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		text := strings.TrimSpace(string(snippet))
		e := &Error{Status: resp.StatusCode, Answer: text, msg: fmt.Sprintf("the channel's URL answered %s: %s", resp.Status, text)}
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
			e.RetryAfter = time.Duration(s) * time.Second
		}
		return e
	}
	if answer != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(answer); err != nil {
			return fmt.Errorf("read the channel's answer: %w", err)
		}
		return nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return nil
}

// Error is a receiver's answer other than 2xx: its status, the start of
// its body (Answer) and how long it asked to wait (Retry-After).
type Error struct {
	Status     int
	RetryAfter time.Duration
	Answer     string

	msg string
}

func (e *Error) Error() string { return e.msg }

// Final says whether sending again can't change the answer: a 4xx other
// than a timeout or a rate limit. Retry stops at one.
func (e *Error) Final() bool {
	return e.Status/100 == 4 && e.Status != http.StatusRequestTimeout && e.Status != http.StatusTooManyRequests
}
