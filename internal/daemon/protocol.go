package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultDir returns ~/.browser-harness (or os.TempDir fallback).
func DefaultDir() string {
	if env := strings.TrimSpace(os.Getenv("BROWSER_HARNESS_DIR")); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), "browser-harness")
	}
	return filepath.Join(home, ".browser-harness")
}

// DefaultSocketPath returns the default IPC socket path.
func DefaultSocketPath() string {
	if env := strings.TrimSpace(os.Getenv("BROWSER_HARNESS_SOCKET")); env != "" {
		return env
	}
	return filepath.Join(DefaultDir(), "daemon.sock")
}

// Request is a line-delimited JSON-RPC 2.0 request over the daemon IPC socket.
type Request struct {
	ID     int64           `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// RPCError represents a structured error returned by the daemon.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("daemon rpc error %d: %s", e.Code, e.Message)
}

// Response is a line-delimited JSON-RPC 2.0 response over the daemon IPC socket.
type Response struct {
	ID     int64           `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
}

// StatusInfo reports daemon and Chrome connection state.
type StatusInfo struct {
	PID            int    `json:"pid"`
	SocketPath     string `json:"socketPath"`
	UptimeSeconds  int64  `json:"uptimeSeconds"`
	Connected      bool   `json:"connected"`
	ChromeURL      string `json:"chromeUrl,omitempty"`
	ChromeSource   string `json:"chromeSource,omitempty"`
	ActiveTargetID string `json:"activeTargetId,omitempty"`
}

type URLParams struct {
	URL      string `json:"url"`
	WaitLoad bool   `json:"waitLoad,omitempty"`
}

type TargetIDParams struct {
	TargetID string `json:"targetId,omitempty"`
}

type EvalParams struct {
	Expression string `json:"expression"`
}

type ClickParams struct {
	Selector string   `json:"selector,omitempty"`
	X        *float64 `json:"x,omitempty"`
	Y        *float64 `json:"y,omitempty"`
}

type TypeParams struct {
	Text string `json:"text"`
}

type FillParams struct {
	Selector string `json:"selector"`
	Text     string `json:"text"`
	Clear    bool   `json:"clear"`
}

type KeyParams struct {
	Key string `json:"key"`
}

type ScrollParams struct {
	DeltaX float64 `json:"deltaX"`
	DeltaY float64 `json:"deltaY"`
}

type ScreenshotParams struct {
	Format   string `json:"format,omitempty"`
	Quality  int    `json:"quality,omitempty"`
	FullPage bool   `json:"fullPage,omitempty"`
	MaxWidth int    `json:"maxWidth,omitempty"`
}

type ScreenshotResult struct {
	DataBase64 string `json:"dataBase64"`
	MIMEType   string `json:"mimeType"`
}

type BrowserFetchParams struct {
	URL     string            `json:"url"`
	Method  string            `json:"method,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
}

type CDPSendParams struct {
	TargetID string          `json:"targetId,omitempty"`
	Method   string          `json:"method"`
	Params   json.RawMessage `json:"params,omitempty"`
}

type JevRunParams struct {
	Task        string `json:"task"`
	StartURL    string `json:"startUrl,omitempty"`
	MaxSteps    int    `json:"maxSteps,omitempty"`
	Provider    string `json:"provider,omitempty"`
	SystemOne   string `json:"systemOneUrl,omitempty"`
	Model       string `json:"model,omitempty"`
	TextBaseURL string `json:"textBaseUrl,omitempty"`
	TextModel   string `json:"textModel,omitempty"`
}
