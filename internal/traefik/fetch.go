package traefik

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// maxAttempts is how often a read is tried before it counts as failed.
const maxAttempts = 3

// maxBody bounds a response from Traefik or Pangolin.
const maxBody = 32 << 20

// get reads url and returns the body of a 200 response. A connection error,
// a 429 or a 5xx is tried again with a growing pause, since Traefik and
// Pangolin restart now and then; any other answer fails at once. name is the
// API's name for error messages, which never include the body.
func get(ctx context.Context, client *http.Client, name, url string, header http.Header, sleep func(context.Context, time.Duration) error) ([]byte, error) {
	var last error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			if err := sleep(ctx, time.Duration(250<<(attempt-1))*time.Millisecond); err != nil {
				return nil, err
			}
		}
		body, retry, err := getOnce(ctx, client, name, url, header)
		if err == nil {
			return body, nil
		}
		if !retry {
			return nil, err
		}
		last = err
	}
	return nil, last
}

func getOnce(ctx context.Context, client *http.Client, name, url string, header http.Header) ([]byte, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false, fmt.Errorf("%s request: %w", name, err)
	}
	if header != nil {
		req.Header = header.Clone()
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, true, fmt.Errorf("%s API is unreachable", name)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		retry := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return nil, retry, fmt.Errorf("%s API returned HTTP %d", name, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, true, fmt.Errorf("%s API response was interrupted", name)
	}
	if len(body) > maxBody {
		return nil, false, fmt.Errorf("%s API response is too large", name)
	}
	return body, false, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

var errNoName = errors.New("a router has no name")
