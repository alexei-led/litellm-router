package fetch

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

type Sleeper func(time.Duration)

type Client struct {
	HTTP        *http.Client
	MaxAttempts int
	Sleep       Sleeper
}

func retryable(status int) bool {
	switch status {
	case 429, 500, 502, 503, 504:
		return true
	}
	return false
}

func (c *Client) Get(ctx context.Context, url string) ([]byte, int, error) {
	max := c.MaxAttempts
	if max < 1 {
		max = 1
	}
	var lastBody []byte
	lastStatus := 0
	var lastErr error
	for attempt := 1; attempt <= max; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, 0, err
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			lastErr = err
			lastBody, lastStatus = nil, 0
		} else {
			body, readErr := io.ReadAll(resp.Body)
			resp.Body.Close()
			if readErr != nil {
				lastErr = readErr
				lastBody, lastStatus = body, resp.StatusCode
			} else {
				lastBody, lastStatus, lastErr = body, resp.StatusCode, nil
				if !retryable(resp.StatusCode) {
					return body, resp.StatusCode, nil
				}
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		if attempt < max && c.Sleep != nil {
			c.Sleep((100 * time.Millisecond) << uint(attempt-1))
		}
	}
	if lastErr != nil {
		return lastBody, lastStatus, fmt.Errorf("gave up after %d attempts: %w", max, lastErr)
	}
	return lastBody, lastStatus, fmt.Errorf("gave up after %d attempts: status %d", max, lastStatus)
}
