package ai

import (
	"bytes"
	"context"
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

// aiManagerPollInterval is the default poll interval; a variable so tests can shorten it.
var aiManagerPollInterval = aiManagerDefaultPoll

// aiManagerAsyncCall submits body to {baseURL}/v1/chat in request-reply mode and
// waits for the result. It returns the final HTTP status and body exactly as the
// synchronous endpoint would, so callers keep their existing reply handling.
//
// An ai-manager without request-reply support answers the POST with the reply
// itself (not 202); that reply is returned as is. The overall wait is bounded by
// ctx: when it ends, the job keeps running in ai-manager and the error carries its ID.
func aiManagerAsyncCall(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	setAuth func(*http.Request),
	body []byte,
	maxBody int64,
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

	// 1. Submit. 202 means the job was queued; anything else is a final answer.
	resp, raw, err := do(http.MethodPost, "/v1/chat", body)
	if err != nil {
		return 0, nil, err
	}
	if resp.StatusCode != http.StatusAccepted {
		return resp.StatusCode, raw, nil
	}
	wait := retryAfter(resp.Header.Get("Retry-After"))

	// 2. Poll the result endpoint until it stops answering 202.
	resultPath := "/v1/requests/" + id + "/result"
	for {
		// Wait before each poll; give up when the caller's context ends.
		if !sleepCtx(ctx, wait) {
			return 0, nil, fmt.Errorf("request %s still running in ai-manager: %w", id, ctx.Err())
		}
		resp, raw, err = do(http.MethodGet, resultPath, nil)
		if err != nil {
			return 0, nil, fmt.Errorf("poll request %s: %w", id, err)
		}
		// 202 = still pending/processing: honour the server's Retry-After and poll again.
		if resp.StatusCode == http.StatusAccepted {
			wait = retryAfter(resp.Header.Get("Retry-After"))
			continue
		}
		// 200 = the reply; 4xx/5xx = the AI call's failure, same shape as sync mode.
		return resp.StatusCode, raw, nil
	}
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
