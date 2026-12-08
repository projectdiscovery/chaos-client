package chaos

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/projectdiscovery/retryablehttp-go"
)

type closeTracker struct {
	io.Reader
	closed *atomic.Bool
}

func (c closeTracker) Close() error { c.closed.Store(true); return nil }

type funcTransport func(*http.Request) (*http.Response, error)

func (f funcTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The rate limiter is created from the first response that carries the limit
// header. Concurrent requests on one client must not race on that field (run
// with -race).
func TestClientDoRateLimitInitIsRaceFree(t *testing.T) {
	c := &Client{httpClient: retryablehttp.NewWithHTTPClient(&http.Client{Transport: funcTransport(func(r *http.Request) (*http.Response, error) {
		h := http.Header{}
		h.Set("X-Ratelimit-Limit", "100000")
		return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
	})}, retryablehttp.DefaultOptionsSingle)}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := retryablehttp.NewRequest(http.MethodGet, "https://dns.projectdiscovery.io/dns/example.com", nil)
			if err != nil {
				t.Error(err)
				return
			}
			resp, err := c.do(req)
			if err != nil {
				t.Error(err)
				return
			}
			_ = resp.Body.Close()
		}()
	}
	wg.Wait()
}

