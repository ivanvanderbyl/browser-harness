package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// HTTPResponse represents a direct or in-browser HTTP fetch response.
type HTTPResponse struct {
	Status  int               `json:"status"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body"`
}

// HTTPGet performs a direct HTTP GET without browser overhead.
func HTTPGet(ctx context.Context, url string, headers map[string]string) (*HTTPResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	hdrs := make(map[string]string, len(resp.Header))
	for k, v := range resp.Header {
		hdrs[k] = strings.Join(v, ", ")
	}
	return &HTTPResponse{
		Status:  resp.StatusCode,
		URL:     resp.Request.URL.String(),
		Headers: hdrs,
		Body:    string(body),
	}, nil
}

// BrowserFetch executes fetch() inside the active browser page so authenticated cookies and origin context apply.
func (h *Harness) BrowserFetch(ctx context.Context, url, method string, headers map[string]string, body string) (*HTTPResponse, error) {
	if method == "" {
		method = http.MethodGet
	}
	reqSpec := struct {
		URL     string            `json:"url"`
		Method  string            `json:"method"`
		Headers map[string]string `json:"headers,omitempty"`
		Body    string            `json:"body,omitempty"`
	}{
		URL:     url,
		Method:  method,
		Headers: headers,
		Body:    body,
	}
	specJSON, err := json.Marshal(reqSpec)
	if err != nil {
		return nil, err
	}

	expr := fmt.Sprintf(`(async () => {
		const spec = %s;
		const init = { method: spec.method, credentials: 'include' };
		if (spec.headers) init.headers = spec.headers;
		if (spec.body && spec.method !== 'GET' && spec.method !== 'HEAD') init.body = spec.body;
		const res = await fetch(spec.url, init);
		const text = await res.text();
		const headers = {};
		res.headers.forEach((v, k) => { headers[k] = v; });
		return { status: res.status, url: res.url, headers, body: text };
	})()`, specJSON)

	var out HTTPResponse
	if err := h.EvalInto(ctx, expr, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
