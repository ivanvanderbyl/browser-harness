package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// VersionInfo represents the JSON payload returned by Chrome's /json/version endpoint.
type VersionInfo struct {
	Browser              string `json:"Browser"`
	ProtocolVersion      string `json:"Protocol-Version"`
	UserAgent            string `json:"User-Agent"`
	V8Version            string `json:"V8-Version"`
	WebKitVersion        string `json:"WebKit-Version"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// TargetInfo represents an entry returned by Chrome's /json/list endpoint.
type TargetInfo struct {
	Description          string `json:"description"`
	DevToolsFrontendURL  string `json:"devtoolsFrontendUrl"`
	ID                   string `json:"id"`
	Title                string `json:"title"`
	Type                 string `json:"type"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// FetchVersion queries Chrome's /json/version HTTP endpoint.
func FetchVersion(ctx context.Context, httpBaseURL string) (*VersionInfo, error) {
	u, err := joinHTTPPath(httpBaseURL, "/json/version")
	if err != nil {
		return nil, err
	}
	var info VersionInfo
	if err := getJSON(ctx, http.MethodGet, u, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// ListTargets queries Chrome's /json/list HTTP endpoint.
func ListTargets(ctx context.Context, httpBaseURL string) ([]TargetInfo, error) {
	u, err := joinHTTPPath(httpBaseURL, "/json/list")
	if err != nil {
		return nil, err
	}
	var targets []TargetInfo
	if err := getJSON(ctx, http.MethodGet, u, &targets); err != nil {
		return nil, err
	}
	return targets, nil
}

// NewTarget opens a new tab via Chrome's /json/new HTTP endpoint.
func NewTarget(ctx context.Context, httpBaseURL, targetURL string) (*TargetInfo, error) {
	path := "/json/new"
	if targetURL != "" {
		path += "?" + url.QueryEscape(targetURL)
	}
	u, err := joinHTTPPath(httpBaseURL, path)
	if err != nil {
		return nil, err
	}
	var info TargetInfo
	if err := getJSON(ctx, http.MethodPut, u, &info); err != nil {
		// Older Chrome versions accept GET on /json/new.
		if getErr := getJSON(ctx, http.MethodGet, u, &info); getErr != nil {
			return nil, err
		}
	}
	return &info, nil
}

// CloseTarget closes a tab via Chrome's /json/close/{id} HTTP endpoint.
func CloseTarget(ctx context.Context, httpBaseURL, targetID string) error {
	u, err := joinHTTPPath(httpBaseURL, "/json/close/"+url.PathEscape(targetID))
	if err != nil {
		return err
	}
	return getJSON(ctx, http.MethodGet, u, nil)
}

// ResolveWebSocketURL normalizes a ws://, wss://, http://, https://, or host:port endpoint
// into a Chrome browser WebSocket debugger URL.
func ResolveWebSocketURL(ctx context.Context, endpoint string) (string, error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return "", fmt.Errorf("empty CDP endpoint")
	}
	if strings.HasPrefix(endpoint, "ws://") || strings.HasPrefix(endpoint, "wss://") {
		return endpoint, nil
	}
	if !strings.Contains(endpoint, "://") {
		endpoint = "http://" + endpoint
	}
	info, err := FetchVersion(ctx, endpoint)
	if err != nil {
		return "", err
	}
	if info.WebSocketDebuggerURL == "" {
		return "", fmt.Errorf("chrome /json/version at %s omitted webSocketDebuggerUrl", SanitizeURL(endpoint))
	}
	return info.WebSocketDebuggerURL, nil
}

// SanitizeURL strips userinfo, query parameters (such as auth tokens), and sensitive path suffixes
// for safe logging and error reporting.
func SanitizeURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" {
		if idx := strings.IndexAny(raw, "?#"); idx != -1 {
			return raw[:idx]
		}
		return raw
	}
	if parsed.Host == "" {
		return parsed.Scheme + "://"
	}
	return parsed.Scheme + "://" + parsed.Host
}

func joinHTTPPath(baseURL, pathAndQuery string) (string, error) {
	baseURL = strings.TrimSpace(baseURL)
	if !strings.Contains(baseURL, "://") {
		baseURL = "http://" + baseURL
	}
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("invalid base URL: %w", err)
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	if strings.Contains(pathAndQuery, "?") {
		parts := strings.SplitN(pathAndQuery, "?", 2)
		parsed.Path += parts[0]
		if parsed.RawQuery != "" {
			parsed.RawQuery += "&" + parts[1]
		} else {
			parsed.RawQuery = parts[1]
		}
	} else {
		parsed.Path += pathAndQuery
	}
	return parsed.String(), nil
}

func getJSON(ctx context.Context, method, fullURL string, dst any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			urlErr.URL = SanitizeURL(urlErr.URL)
		}
		return fmt.Errorf("%s %s failed: %w", method, SanitizeURL(fullURL), err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s returned %d: %s", method, SanitizeURL(fullURL), resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if dst != nil {
		if err := json.Unmarshal(body, dst); err != nil {
			return fmt.Errorf("decode %s response: %w", SanitizeURL(fullURL), err)
		}
	}
	return nil
}
