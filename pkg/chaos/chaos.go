package chaos

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	jsoniter "github.com/json-iterator/go"
	"github.com/pkg/errors"
	"github.com/projectdiscovery/ratelimit"
	"github.com/projectdiscovery/retryablehttp-go"
	pdhttputil "github.com/projectdiscovery/utils/http"
	updateutils "github.com/projectdiscovery/utils/update"
	urlutil "github.com/projectdiscovery/utils/url"
)

const (
	// Version is the current Version of chaos
	Version = `0.5.2`
)

var (
	IsSDK = true
)

// Client is a client for making requests to chaos API
type Client struct {
	apiKey     string
	httpClient *retryablehttp.Client
	ratelimit  *ratelimit.Limiter
	// mu guards ratelimit, which is created lazily by concurrent requests.
	mu sync.Mutex
}

// do adds apiKey and implements rate limit
func (c *Client) do(request *retryablehttp.Request) (*http.Response, error) {
	request.Header.Set("Authorization", c.apiKey)
	c.mu.Lock()
	limiter := c.ratelimit
	c.mu.Unlock()
	if limiter != nil {
		limiter.Take()
	}
	// add pdtm required metadata
	if request.Params == nil {
		request.Params = urlutil.NewOrderedParams()
	}
	request.Params.Merge(updateutils.GetpdtmParams(Version))
	if IsSDK {
		request.Params.Add("sdk", "true")
	}
	request.Update()

	resp, err := c.httpClient.Do(request)
	if resp != nil {
		c.mu.Lock()
		if c.ratelimit == nil {
			rl := resp.Header.Get("X-Ratelimit-Limit")
			rlMax, err := strconv.Atoi(rl)
			if err == nil && rlMax > 0 {
				// if er then ratelimit header is not present. Hence no rate limit
				c.ratelimit = ratelimit.New(context.Background(), uint(rlMax), time.Minute)
			}
		}
		c.mu.Unlock()
	}
	return resp, err
}

// New creates a new client for chaos API communication
func New(apiKey string) *Client {
	httpclient := retryablehttp.NewClient(retryablehttp.DefaultOptionsSingle)
	return &Client{httpClient: httpclient, apiKey: apiKey}
}

// GetStatisticsRequest is the request for a domain statistics
type GetStatisticsRequest struct {
	Domain string
}

// GetStatisticsResponse is the response for a statistics request
type GetStatisticsResponse struct {
	Subdomains uint64 `json:"subdomains"`
}

// GetStatistics returns the statistics for a given domain.
func (c *Client) GetStatistics(req *GetStatisticsRequest) (*GetStatisticsResponse, error) {
	request, err := retryablehttp.NewRequest(http.MethodGet, fmt.Sprintf("https://dns.projectdiscovery.io/dns/%s", escapeDomain(req.Domain)), nil)
	if err != nil {
		return nil, errors.Wrap(err, "could not create request.")
	}

	resp, err := c.do(request)
	if err != nil {
		return nil, errors.Wrap(err, "could not make request.")
	}

	defer pdhttputil.DrainResponseBody(resp)

	if resp.StatusCode != http.StatusOK {
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, errors.Wrap(err, "could not read response.")
		}
		return nil, InvalidStatusCodeError{StatusCode: resp.StatusCode, Message: body}
	}

	response := GetStatisticsResponse{}
	err = jsoniter.NewDecoder(resp.Body).Decode(&response)
	if err != nil {
		return nil, errors.Wrap(err, "could not unmarshal results.")
	}

	return &response, nil
}

// SubdomainsRequest is the request for a host subdomains.
type SubdomainsRequest struct {
	Domain       string
	OutputFormat string
}

// Result is the response for a host subdomains.
type Result struct {
	Subdomain string
	Reader    *io.ReadCloser
	Error     error
}

// GetSubdomains returns the subdomains for a given domain.
func (c *Client) GetSubdomains(req *SubdomainsRequest) chan *Result {
	results := make(chan *Result)
	go func(results chan *Result) {
		defer close(results)

		request, err := retryablehttp.NewRequest(http.MethodGet, fmt.Sprintf("https://dns.projectdiscovery.io/dns/%s/subdomains", escapeDomain(req.Domain)), nil)
		if err != nil {
			results <- &Result{Error: errors.Wrap(err, "could not create request.")}
			return
		}

		resp, err := c.do(request)
		if err != nil {
			results <- &Result{Error: errors.Wrap(err, "could not make request.")}
			return
		}

		if resp.StatusCode != http.StatusOK {
			defer pdhttputil.DrainResponseBody(resp)
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				results <- &Result{Error: errors.Wrap(err, "could not read response.")}
				return
			}
			results <- &Result{Error: InvalidStatusCodeError{StatusCode: resp.StatusCode, Message: body}}
			return
		}

		switch req.OutputFormat {
		case "json":
			results <- &Result{Reader: &resp.Body}
		default:
			defer pdhttputil.DrainResponseBody(resp)
			d := json.NewDecoder(resp.Body)
			for _, token := range []string{"{", "domain", req.Domain, "subdomains", "["} {
				if err := expectToken(d, token); err != nil {
					results <- &Result{Error: errors.Wrap(err, "could not decode subdomains response")}
					return
				}
			}

			for d.More() {
				token, err := d.Token()
				if err != nil {
					results <- &Result{Error: errors.Wrap(err, "could not decode subdomain")}
					return
				}
				subdomain, ok := token.(string)
				if !ok {
					results <- &Result{Error: fmt.Errorf("expected subdomain string, got %v", token)}
					return
				}
				results <- &Result{Subdomain: subdomain}
			}
			if err := expectToken(d, "]"); err != nil {
				results <- &Result{Error: errors.Wrap(err, "could not decode subdomains response")}
				return
			}
			// skip any fields that follow the subdomains array
			for d.More() {
				if _, err := d.Token(); err != nil {
					results <- &Result{Error: errors.Wrap(err, "could not decode subdomains response")}
					return
				}
				var v json.RawMessage
				if err := d.Decode(&v); err != nil {
					results <- &Result{Error: errors.Wrap(err, "could not decode subdomains response")}
					return
				}
			}
			if err := expectToken(d, "}"); err != nil {
				results <- &Result{Error: errors.Wrap(err, "could not decode subdomains response")}
				return
			}
		}
	}(results)

	return results
}

// escapeDomain escapes a domain for use as a single URL path segment, so a
// value containing "/", "?", or "#" cannot change which API endpoint the
// authenticated request is sent to.
func escapeDomain(domain string) string {
	escaped := url.PathEscape(domain)
	if escaped == "." || escaped == ".." {
		// PathEscape leaves dots alone, but a bare dot segment would be
		// resolved away by the server instead of naming a domain.
		escaped = strings.ReplaceAll(escaped, ".", "%2E")
	}
	return escaped
}

func expectToken(d *json.Decoder, value string) error {
	token, err := d.Token()
	if err != nil {
		return err
	}
	if !strings.EqualFold(fmt.Sprint(token), value) {
		return fmt.Errorf("expected JSON token %q, got %v", value, token)
	}
	return nil
}

type BBQData struct {
	Domain            string   `json:"domain"`
	Subdomain         string   `json:"subdomain"`
	StatusCode        string   `json:"dns-status-code"`
	A                 []string `json:"a,omitempty"`
	CNAME             []string `json:"cname,omitempty"`
	AAAA              []string `json:"aaaa,omitempty"`
	MX                []string `json:"mx,omitempty"`
	SOA               []string `json:"soa,omitempty"`
	NS                []string `json:"ns,omitempty"`
	Wildcard          bool     `json:"wildcard"`
	HTTPUrl           string   `json:"http_url,omitempty"`
	HTTPStatusCode    int      `json:"http_status_code,omitempty"`
	HTTPContentLength int      `json:"http_content_length,omitempty"`
	HTTPTitle         string   `json:"http_title,omitempty"`
}

type BBQResult struct {
	Data   []byte
	Reader *io.ReadCloser
	Error  error
}

func (c *Client) GetBBQSubdomains(req *SubdomainsRequest) chan *BBQResult {
	results := make(chan *BBQResult)
	go func(results chan *BBQResult) {
		defer close(results)

		request, err := retryablehttp.NewRequest(http.MethodGet, fmt.Sprintf("https://dns.projectdiscovery.io/dns/%s/public-recon-data", escapeDomain(req.Domain)), nil)
		if err != nil {
			results <- &BBQResult{Error: errors.Wrap(err, "could not create request.")}
			return
		}

		resp, err := c.do(request)
		if err != nil {
			results <- &BBQResult{Error: errors.Wrap(err, "could not make request.")}
			return
		}

		if resp.StatusCode != http.StatusOK {
			defer pdhttputil.DrainResponseBody(resp)
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				results <- &BBQResult{Error: errors.Wrap(err, "could not read response.")}
				return
			}
			results <- &BBQResult{Error: InvalidStatusCodeError{StatusCode: resp.StatusCode, Message: body}}
			return
		}

		switch req.OutputFormat {
		case "json":
			results <- &BBQResult{Reader: &resp.Body}
		default:
			defer pdhttputil.DrainResponseBody(resp)
			scanner := bufio.NewScanner(resp.Body)
			const maxCapacity = 1024 * 1024
			buf := make([]byte, maxCapacity)
			scanner.Buffer(buf, maxCapacity)
			for scanner.Scan() {
				results <- &BBQResult{Data: append([]byte(nil), scanner.Bytes()...)}
			}
			if err := scanner.Err(); err != nil {
				results <- &BBQResult{Error: errors.Wrap(err, "could not read recon data")}
			}
		}

	}(results)

	return results
}

// PutSubdomainsRequest is the request for uploading subdomains.
type PutSubdomainsRequest struct {
	Contents io.Reader
}

// PutSubdomainsResponse is the response for a subdomains upload request.
type PutSubdomainsResponse struct{}

// PutSubdomains uploads the subdomains to Chaos API.
func (c *Client) PutSubdomains(req *PutSubdomainsRequest) (*PutSubdomainsResponse, error) {
	request, err := retryablehttp.NewRequest(http.MethodPost, "https://dns.projectdiscovery.io/dns/add", req.Contents)
	if err != nil {
		return nil, errors.Wrap(err, "could not create request.")
	}

	resp, err := c.do(request)
	if err != nil {
		return nil, errors.Wrap(err, "could not make request.")
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, errors.Wrap(err, "could not read response.")
		}
		return nil, InvalidStatusCodeError{StatusCode: resp.StatusCode, Message: body}
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return &PutSubdomainsResponse{}, nil
}

type InvalidStatusCodeError struct {
	StatusCode int
	Message    []byte
}

func (e InvalidStatusCodeError) Error() string {
	return fmt.Sprintf("invalid status code received: %d - %s", e.StatusCode, e.Message)
}
