package chaos

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/projectdiscovery/retryablehttp-go"
)

type closeTracker struct {
	io.Reader
	closed *atomic.Bool
}

func (c closeTracker) Close() error { c.closed.Store(true); return nil }

// A non-200 reply must have its body closed, like the success path does.
func TestGetStatisticsClosesBodyOnErrorStatus(t *testing.T) {
	var closed atomic.Bool
	c := &Client{httpClient: retryablehttp.NewWithHTTPClient(&http.Client{Transport: funcTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: closeTracker{strings.NewReader("denied"), &closed}, Request: r}, nil
	})}, retryablehttp.DefaultOptionsSingle)}

	_, err := c.GetStatistics(&GetStatisticsRequest{Domain: "example.com"})
	if _, ok := err.(InvalidStatusCodeError); !ok {
		t.Fatalf("err = %v, want InvalidStatusCodeError", err)
	}
	if !closed.Load() {
		t.Fatal("response body was not closed")
	}
}
