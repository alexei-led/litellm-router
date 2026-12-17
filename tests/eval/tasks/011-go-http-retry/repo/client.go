package fetch

import (
	"context"
	"net/http"
	"time"
)

type Sleeper func(time.Duration)

type Client struct {
	HTTP        *http.Client
	MaxAttempts int
	Sleep       Sleeper
}

func (c *Client) Get(ctx context.Context, url string) ([]byte, int, error) {
	panic("not implemented")
}
