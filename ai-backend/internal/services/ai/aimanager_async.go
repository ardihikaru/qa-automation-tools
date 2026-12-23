package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Request-reply (async) mode of ai-manager.
//
// Sending POST /v1/chat with an X-Request-ID header makes ai-manager answer 202
// Accepted at once and run the AI call in the background. The client then polls
// GET /v1/requests/{id}/result, which answers 202 while the job runs and, when it
// is done, the same status and body a synchronous call would have returned.
// No HTTP connection stays open for minutes.

const (
	// aiManagerRequestIDHeader turns on request-reply mode on POST /v1/chat.
	aiManagerRequestIDHeader = "X-Request-ID"
	// aiManagerDefaultPoll is the poll interval when ai-manager sends no usable Retry-After.
	aiManagerDefaultPoll = 2 * time.Second
	// aiManagerMaxPoll caps a Retry-After value so a bad header cannot stall the poll loop.
	aiManagerMaxPoll = 10 * time.Second
	// aiManagerTransportRetries is how many times one HTTP call is retried on a network error.
	// Retrying is safe: the request ID stays the same, so ai-manager never runs the job twice.
	aiManagerTransportRetries = 3
)

// Request-reply statuses. The first four are ai-manager's; RequestAbandoned is set by this
// backend when it stops waiting (deadline, cancel or network loss) while the job may still run.
const (
	RequestPending    = "pending"
	RequestProcessing = "processing"
	RequestCompleted  = "completed"
	RequestFailed     = "failed"
	RequestAbandoned  = "abandoned"
)

// RequestStatus is one observed state of a request-reply request.
type RequestStatus struct {
	RequestID  string // the X-Request-ID this backend chose
	Status     string // one of the Request* constants
	HTTPStatus int    // final HTTP status of the AI call; 0 while it runs
	Error      string // failure text from ai-manager or the client side; "" on success
}

// aiManagerStatusReply is the body of GET /v1/requests/{id} (subset).
type aiManagerStatusReply struct {
	Status     string `json:"status"`
	Error      string `json:"error"`
	HTTPStatus int    `json:"http_status"`
}

// aiManagerPollInterval is the default poll interval; a variable so tests can shorten it.
var aiManagerPollInterval = aiManagerDefaultPoll

// aiManagerAsyncCall submits body to {baseURL}/v1/chat in request-reply mode and
// waits for the result. It returns the final HTTP status and body exactly as the
// synchronous endpoint would, so callers keep their existing reply handling.
//
// An ai-manager without request-reply support answers the POST with the reply
// itself (not 202); that reply is returned as is. The overall wait is bounded by
// ctx: when it ends, the job keeps running in ai-manager and the error carries its ID.
//
// report, when not nil, receives every status change of the request (pending,
// processing, then completed/failed, or abandoned when this side gives up). It is
// called synchronously from the poll loop, so it must return quickly.
func aiManagerAsyncCall(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	setAuth func(*http.Request),
	body []byte,
	maxBody int64,
	report func(RequestStatus),
) (int, []byte, error) {
	// Base URL without a trailing slash, so the joined paths stay clean.
	baseURL = strings.TrimRight(baseURL, "/")
	// A fresh ID per question; ai-manager would replay the old reply for a reused ID.
	id := uuid.NewString()

	// do builds and sends one request, retrying network errors with the same ID.
	do := func(method, path string, payload []byte) (*http.Response, []byte, error) {
		var lastErr error
		for attempt := 0; attempt < aiManagerTransportRetries; attempt++ {
			// Body reader is rebuilt per attempt because a sent reader is consumed.
			var rd io.Reader
			if payload != nil {
				rd = bytes.NewReader(payload)
			}
			req, err := http.NewRequestWithContext(ctx, method, baseURL+path, rd)
			if err != nil {
				return nil, nil, err
			}
			// Every call carries the same auth; JSON content type only on the POST.
			setAuth(req)
			req.Header.Set(aiManagerRequestIDHeader, id)
			if payload != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, err := client.Do(req)
			if err != nil {
				lastErr = err
				// Stop retrying once the caller's deadline or cancel has fired.
				if ctx.Err() != nil {
					break
				}
				// Short back-off before retrying the same request.
				if !sleepCtx(ctx, time.Duration(attempt+1)*500*time.Millisecond) {
					break
				}
				continue
			}
			// Read the whole (size-limited) body so the connection can be reused.
			raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
			resp.Body.Close()
			if err != nil {
				return nil, nil, fmt.Errorf("read body: %w", err)
			}
			return resp, raw, nil
		}
		return nil, nil, lastErr
	}

	// last is the most recent status sent to report; only changes are reported.
	last := ""
	emit := func(st RequestStatus) {
		if report == nil || (st.Status == last && st.Status != RequestAbandoned) {
			return
		}
		last = st.Status
		st.RequestID = id
		report(st)
	}
	// final reports the outcome of a finished call from its HTTP status and body.
	final := func(status int, raw []byte) {
		if status == http.StatusOK {
			emit(RequestStatus{Status: RequestCompleted, HTTPStatus: status})
			return
		}
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		emit(RequestStatus{Status: RequestFailed, HTTPStatus: status, Error: e.Error})
	}
	// abandon reports that this side stopped waiting and returns err unchanged.
	abandon := func(err error) error {
		emit(RequestStatus{Status: RequestAbandoned, Error: err.Error()})
		return err
	}

	// 1. Submit. 202 means the job was queued; anything else is a final answer.
	resp, raw, err := do(http.MethodPost, "/v1/chat", body)
	if err != nil {
		return 0, nil, abandon(err)
	}
	if resp.StatusCode != http.StatusAccepted {
		// Synchronous answer (ai-manager without request-reply, or an early rejection).
		final(resp.StatusCode, raw)
		return resp.StatusCode, raw, nil
	}
	// The submit reply carries the first status (normally "pending").
	var sub aiManagerStatusReply
	_ = json.Unmarshal(raw, &sub)
	if sub.Status == "" {
		sub.Status = RequestPending
	}
	emit(RequestStatus{Status: sub.Status})
	wait := retryAfter(resp.Header.Get("Retry-After"))

	// 2. Poll the status endpoint until the job is completed or failed.
	statusPath := "/v1/requests/" + id
	for {
		// Wait before each poll; give up when the caller's context ends.
		if !sleepCtx(ctx, wait) {
			return 0, nil, abandon(fmt.Errorf("request %s still running in ai-manager: %w", id, ctx.Err()))
		}
		resp, raw, err = do(http.MethodGet, statusPath, nil)
		if err != nil {
			// The deadline can also fire during a poll: the job is still running then too.
			if ctx.Err() != nil {
				return 0, nil, abandon(fmt.Errorf("request %s still running in ai-manager: %w", id, ctx.Err()))
			}
			return 0, nil, abandon(fmt.Errorf("poll request %s: %w", id, err))
		}
		// A non-200 status poll (unknown/expired ID, auth) is final: hand it back like a reply.
		if resp.StatusCode != http.StatusOK {
			final(resp.StatusCode, raw)
			return resp.StatusCode, raw, nil
		}
		var st aiManagerStatusReply
		_ = json.Unmarshal(raw, &st)
		// Still queued or running: record the state and poll again.
		if st.Status != RequestCompleted && st.Status != RequestFailed {
			if st.Status != "" {
				emit(RequestStatus{Status: st.Status})
			}
			wait = retryAfter(resp.Header.Get("Retry-After"))
			continue
		}
		break
	}

	// 3. Fetch the result: 200 = the reply; 4xx/5xx = the failure, same shape as sync mode.
	resp, raw, err = do(http.MethodGet, statusPath+"/result", nil)
	if err != nil {
		return 0, nil, abandon(fmt.Errorf("fetch result %s: %w", id, err))
	}
	// A late 202 cannot happen after completed/failed; treat it as a failure, not a reply.
	if resp.StatusCode == http.StatusAccepted {
		return 0, nil, abandon(fmt.Errorf("request %s: result not ready after status %s", id, last))
	}
	final(resp.StatusCode, raw)
	return resp.StatusCode, raw, nil
}

// retryAfter parses a Retry-After value in seconds, falling back to the default
// poll interval and capping it at aiManagerMaxPoll.
func retryAfter(h string) time.Duration {
	secs, err := strconv.Atoi(strings.TrimSpace(h))
	if err != nil || secs <= 0 {
		return aiManagerPollInterval
	}
	if d := time.Duration(secs) * time.Second; d < aiManagerMaxPoll {
		return d
	}
	return aiManagerMaxPoll
}

// sleepCtx waits for d or until ctx ends; it reports whether the full wait elapsed.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
