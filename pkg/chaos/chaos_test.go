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

type responseTransport struct{ body string }

func (r responseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(r.body)), Request: req}, nil
}

func TestGetSubdomainsInvalidResponse(t *testing.T) {
	for _, tt := range []struct {
		name      string
		body      string
		want      []string
		wantError bool
	}{
		{"valid", `{"domain":"example.com","subdomains":["www","api"]}`, []string{"www", "api"}, false},
		{"empty", `{"domain":"example.com","subdomains":[]}`, nil, false},
		{"invalid json", `<html>upstream unavailable</html>`, nil, true},
		{"wrong domain", `{"domain":"other.com","subdomains":["www"]}`, nil, true},
		{"missing array", `{"domain":"example.com"}`, nil, true},
		{"nested array", `{"domain":"example.com","subdomains":[["www"]]}`, nil, true},
		{"nested object", `{"domain":"example.com","subdomains":[{"name":"www"}]}`, nil, true},
		{"wrong type", `{"domain":"example.com","subdomains":[42]}`, nil, true},
		{"null subdomain", `{"domain":"example.com","subdomains":[null]}`, nil, true},
		{"truncated array", `{"domain":"example.com","subdomains":["www",`, []string{"www"}, true},
		{"missing object end", `{"domain":"example.com","subdomains":["www"]`, []string{"www"}, true},
		{"trailing fields", `{"domain":"example.com","subdomains":["www"],"count":1,"meta":{"a":[1,2]}}`, []string{"www"}, false},
		{"truncated trailing field", `{"domain":"example.com","subdomains":["www"],"count":`, []string{"www"}, true},
		{"trailing fields missing object end", `{"domain":"example.com","subdomains":["www"],"count":1`, []string{"www"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &Client{httpClient: retryablehttp.NewWithHTTPClient(&http.Client{Transport: responseTransport{tt.body}}, retryablehttp.DefaultOptionsSingle)}
			var got []string
			var gotError bool
			for result := range c.GetSubdomains(&SubdomainsRequest{Domain: "example.com"}) {
				if result.Error != nil {
					gotError = true
					continue
				}
				got = append(got, result.Subdomain)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("subdomains = %v, want %v", got, tt.want)
			}
			if gotError != tt.wantError {
				t.Errorf("got error = %v, want %v", gotError, tt.wantError)
			}
		})
	}
}

func TestGetSubdomainsJSONOutput(t *testing.T) {
	body := `{"domain":"example.com","subdomains":["www"]}`
	c := &Client{httpClient: retryablehttp.NewWithHTTPClient(&http.Client{Transport: responseTransport{body}}, retryablehttp.DefaultOptionsSingle)}
	var count int
	for result := range c.GetSubdomains(&SubdomainsRequest{Domain: "example.com", OutputFormat: "json"}) {
		count++
		if result.Error != nil {
			t.Fatal(result.Error)
		}
		if result.Reader == nil {
			t.Fatal("missing response reader")
		}
		got, err := io.ReadAll(*result.Reader)
		_ = (*result.Reader).Close()
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != body {
			t.Errorf("response = %q, want %q", got, body)
		}
	}
	if count != 1 {
		t.Errorf("result count = %d, want 1", count)
	}
}

func TestDomainIsEscapedAsSinglePathSegment(t *testing.T) {
	var paths []string
	c := &Client{httpClient: retryablehttp.NewWithHTTPClient(&http.Client{Transport: funcTransport(func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.EscapedPath())
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"subdomains":1}`)), Request: r}, nil
	})}, retryablehttp.DefaultOptionsSingle)}

	domain := "example.com/../add?x=1#frag"
	if _, err := c.GetStatistics(&GetStatisticsRequest{Domain: domain}); err != nil {
		t.Fatal(err)
	}
	for result := range c.GetSubdomains(&SubdomainsRequest{Domain: domain, OutputFormat: "json"}) {
		if result.Error != nil {
			t.Fatal(result.Error)
		}
		_ = (*result.Reader).Close()
	}
	for result := range c.GetBBQSubdomains(&SubdomainsRequest{Domain: domain, OutputFormat: "json"}) {
		if result.Error != nil {
			t.Fatal(result.Error)
		}
		_ = (*result.Reader).Close()
	}
	if _, err := c.GetStatistics(&GetStatisticsRequest{Domain: ".."}); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"/dns/example.com%2F..%2Fadd%3Fx=1%23frag",
		"/dns/example.com%2F..%2Fadd%3Fx=1%23frag/subdomains",
		"/dns/example.com%2F..%2Fadd%3Fx=1%23frag/public-recon-data",
		"/dns/%2E%2E",
	}
	if !reflect.DeepEqual(paths, want) {
		t.Errorf("request paths = %v, want %v", paths, want)
	}
}

type failingReadBody struct {
	err    error
	closed bool
}

func (f *failingReadBody) Read([]byte) (int, error) { return 0, f.err }
func (f *failingReadBody) Close() error             { f.closed = true; return nil }

func TestNonOKReadErrorClosesBody(t *testing.T) {
	readErr := errors.New("read failed")
	for _, tc := range []struct {
		name string
		call func(*Client) error
	}{
		{
			name: "GetSubdomains",
			call: func(c *Client) error {
				var err error
				for r := range c.GetSubdomains(&SubdomainsRequest{Domain: "example.com"}) {
					if r.Error != nil && err == nil {
						err = r.Error
					}
				}
				return err
			},
		},
		{
			name: "GetBBQSubdomains",
			call: func(c *Client) error {
				var err error
				for r := range c.GetBBQSubdomains(&SubdomainsRequest{Domain: "example.com"}) {
					if r.Error != nil && err == nil {
						err = r.Error
					}
				}
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &failingReadBody{err: readErr}
			c := &Client{httpClient: retryablehttp.NewWithHTTPClient(&http.Client{Transport: funcTransport(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusInternalServerError, Header: make(http.Header), Body: body, Request: r}, nil
			})}, retryablehttp.DefaultOptionsSingle)}
			if err := tc.call(c); err == nil {
				t.Fatal("expected error")
			}
			if !body.closed {
				t.Fatal("response body was not closed on non-200 read error")
			}
		})
	}
}
