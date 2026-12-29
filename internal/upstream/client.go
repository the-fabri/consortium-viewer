package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultRequestTimeout = 15 * time.Second
	maxErrorBodyBytes     = 8192
	// A 32-DM page can exceed 12 MiB when JSON escapes control characters.
	maxJSONBodyBytes = 16 << 20
)

// ErrRedirectBlocked indicates the upstream attempted an HTTP redirect,
// which is refused to prevent leaking bearer credentials.
var ErrRedirectBlocked = errors.New("upstream redirect blocked")

// ValidateHostURL validates that the upstream base URL is safe to receive bearer credentials:
// - Must be https:// OR http:// targeting a loopback host (127.0.0.1, ::1, localhost).
// - Must not include embedded credentials, query strings, or fragments.
func ValidateHostURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("host URL is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", errors.New("invalid host URL format")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("host URL must use https:// or loopback http://")
	}
	if u.Host == "" {
		return "", errors.New("host URL must include a host")
	}
	if u.User != nil {
		return "", errors.New("host URL must not contain embedded credentials")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("host URL must not contain query parameters or fragments")
	}

	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return "", errors.New("host URL must include a valid hostname")
	}
	if scheme == "http" && !IsLoopbackHostname(hostname) {
		return "", errors.New("plain http:// is only allowed for loopback hosts (127.0.0.1, localhost, ::1); use https:// for remote hosts")
	}

	u.Scheme = scheme
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

// IsLoopbackHostname reports whether hostname refers to the local loopback interface.
func IsLoopbackHostname(hostname string) bool {
	h := strings.ToLower(strings.TrimSpace(hostname))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// Client communicates with a Consortium v2 HTTP server without forwarding browser Origins
// and without following HTTP redirects.
type Client struct {
	baseURL      string
	key          string
	httpClient   *http.Client
	streamClient *http.Client
}

// NewClient creates a validated upstream client. The bearer key is never logged or returned.
func NewClient(baseURL, key string) (*Client, error) {
	validated, err := ValidateHostURL(baseURL)
	if err != nil {
		return nil, err
	}
	trimmedKey := strings.TrimSpace(key)
	if trimmedKey == "" {
		return nil, errors.New("connection key is required")
	}

	transport := &http.Transport{
		Proxy: nil, // Do not silently route bearer keys through ambient HTTP proxies unless configured explicitly.
		DialContext: (&net.Dialer{
			Timeout:   8 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
	}

	streamTransport := transport.Clone()
	streamTransport.ResponseHeaderTimeout = 20 * time.Second

	noRedirect := func(_ *http.Request, _ []*http.Request) error {
		return ErrRedirectBlocked
	}

	return &Client{
		baseURL: validated,
		key:     trimmedKey,
		httpClient: &http.Client{
			Transport:     transport,
			Timeout:       defaultRequestTimeout,
			CheckRedirect: noRedirect,
		},
		streamClient: &http.Client{
			Transport:     streamTransport,
			Timeout:       0, // Streaming SSE connection is governed by request context.
			CheckRedirect: noRedirect,
		},
	}, nil
}

// BaseURL returns the validated upstream host URL (never includes key).
func (c *Client) BaseURL() string {
	return c.baseURL
}

// PostJSON sends a JSON POST request to the given API path (e.g. "/v2/observe" or "/v2/participate")
// and returns the raw HTTP status code, content type, and response body bytes.
// Never sends an Origin header and never follows redirects.
func (c *Client) PostJSON(ctx context.Context, path string, payload any) (int, string, []byte, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return 0, "", nil, fmt.Errorf("encode request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(bodyBytes))
	if err != nil {
		return 0, "", nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.key)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, ErrRedirectBlocked) {
			return 0, "", nil, ErrRedirectBlocked
		}
		return 0, "", nil, sanitizeTransportError(err)
	}
	defer resp.Body.Close()

	limit := int64(maxJSONBodyBytes)
	if resp.StatusCode >= 400 {
		limit = maxErrorBodyBytes
	}
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return resp.StatusCode, resp.Header.Get("Content-Type"), nil, fmt.Errorf("read response: %w", err)
	}

	if int64(len(respBody)) > limit {
		if resp.StatusCode < 400 {
			return resp.StatusCode, "", nil, fmt.Errorf("upstream JSON exceeds %d bytes", limit)
		}
		// Keep the rejection status, without forwarding a partial JSON document.
		respBody = nil
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), respBody, nil
}

// OpenObserveStream initiates POST /v2/observe {"action":"stream"} and returns the raw HTTP response.
// Caller is responsible for closing resp.Body (cancelling ctx also terminates the upstream stream).
func (c *Client) OpenObserveStream(ctx context.Context) (*http.Response, error) {
	payload := []byte(`{"action":"stream"}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v2/observe", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build stream request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+c.key)

	resp, err := c.streamClient.Do(req)
	if err != nil {
		if errors.Is(err, ErrRedirectBlocked) {
			return nil, ErrRedirectBlocked
		}
		return nil, sanitizeTransportError(err)
	}
	return resp, nil
}

// sanitizeTransportError prevents leaking sensitive details while keeping connection diagnostics useful.
func sanitizeTransportError(err error) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("upstream request timed out")
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return errors.New("upstream connection timed out")
	}
	return errors.New("could not reach upstream Consortium server")
}
