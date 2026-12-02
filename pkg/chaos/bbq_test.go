package chaos

import (
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/projectdiscovery/retryablehttp-go"
)

type bbqTransport struct{ body io.ReadCloser }

func (r bbqTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: r.body, Request: req}, nil
}

type failingBBQReader struct{ err error }

func (r failingBBQReader) Read([]byte) (int, error) { return 0, r.err }

func TestGetBBQSubdomainsRetainsResults(t *testing.T) {
	lines := []string{
		`{"domain":"example.com","subdomain":"first"}`,
		`{"domain":"example.com","subdomain":"second","http_title":"` + strings.Repeat("a", 700000) + `"}`,
		`{"domain":"example.com","subdomain":"third","http_title":"` + strings.Repeat("b", 700000) + `"}`,
	}
	c := &Client{httpClient: retryablehttp.NewWithHTTPClient(&http.Client{Transport: bbqTransport{io.NopCloser(strings.NewReader(strings.Join(lines, "\n")))}}, retryablehttp.DefaultOptionsSingle)}
	var results []*BBQResult
	for result := range c.GetBBQSubdomains(&SubdomainsRequest{Domain: "example.com"}) {
		if result.Error != nil {
			t.Fatal(result.Error)
		}
		results = append(results, result)
	}
	if len(results) != len(lines) {
		t.Fatalf("result count = %d, want %d", len(results), len(lines))
	}
	for i, result := range results {
		if string(result.Data) != lines[i] {
			t.Errorf("result %d changed after later results were read", i)
		}
	}
}

func TestGetBBQSubdomainsReportsReadErrors(t *testing.T) {
	readErr := errors.New("response read failed")
	for _, tt := range []struct {
		name        string
		reader      io.Reader
		want        []string
		expectedErr error
	}{
		{"read failure", io.MultiReader(strings.NewReader("first\n"), failingBBQReader{readErr}), []string{"first"}, readErr},
		{"oversized line", strings.NewReader("first\n" + strings.Repeat("a", 1024*1024+1)), []string{"first"}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &Client{httpClient: retryablehttp.NewWithHTTPClient(&http.Client{Transport: bbqTransport{io.NopCloser(tt.reader)}}, retryablehttp.DefaultOptionsSingle)}
			var got []string
			var lastErr error
			for result := range c.GetBBQSubdomains(&SubdomainsRequest{Domain: "example.com"}) {
				if result.Error != nil {
					lastErr = result.Error
					continue
				}
				got = append(got, string(result.Data))
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("results = %v, want %v", got, tt.want)
			}
			if lastErr == nil {
				t.Fatal("stream closed without a read error")
			}
			if tt.expectedErr != nil && !errors.Is(lastErr, tt.expectedErr) {
				t.Errorf("error = %v, want %v", lastErr, tt.expectedErr)
			}
		})
	}
}
