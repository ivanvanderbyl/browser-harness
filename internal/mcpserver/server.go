package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ivanvanderbyl/browser-harness/internal/daemon"
	"github.com/ivanvanderbyl/browser-harness/pkg/harness"
	"github.com/ivanvanderbyl/browser-harness/pkg/jev"
)

// Backend executes daemon RPC methods on behalf of MCP tools.
type Backend interface {
	Call(ctx context.Context, method string, params, dst any) error
}

// LazyDaemonBackend connects to (and auto-spawns if needed) the background daemon on demand.
type LazyDaemonBackend struct {
	opts   daemon.EnsureOptions
	mu     sync.Mutex
	client *daemon.Client
}

// NewLazyDaemonBackend returns a Backend backed by a lazily connected daemon client.
func NewLazyDaemonBackend(opts daemon.EnsureOptions) *LazyDaemonBackend {
	return &LazyDaemonBackend{opts: opts}
}

// Close closes any active daemon client connection.
func (b *LazyDaemonBackend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.client != nil {
		err := b.client.Close()
		b.client = nil
		return err
	}
	return nil
}

// Call invokes method on the daemon, reconnecting once if the socket connection broke.
func (b *LazyDaemonBackend) Call(ctx context.Context, method string, params, dst any) error {
	for attempt := range 2 {
		client, err := b.getClient(ctx)
		if err != nil {
			return err
		}
		err = client.Call(ctx, method, params, dst)
		if err == nil {
			return nil
		}
		var rpcErr *daemon.RPCError
		if errors.As(err, &rpcErr) || ctx.Err() != nil || attempt == 1 {
			return err
		}
		b.resetClient(client)
	}
	return nil
}

func (b *LazyDaemonBackend) getClient(ctx context.Context) (*daemon.Client, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.client != nil {
		return b.client, nil
	}
	client, err := daemon.EnsureRunning(ctx, b.opts)
	if err != nil {
		return nil, err
	}
	b.client = client
	return client, nil
}

func (b *LazyDaemonBackend) resetClient(stale *daemon.Client) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.client == stale {
		_ = b.client.Close()
		b.client = nil
	}
}

// ServeStdio runs the MCP server over stdin/stdout until ctx is canceled or EOF.
func ServeStdio(ctx context.Context, backend Backend, version string) error {
	srv := NewServer(backend, version)
	return srv.Run(ctx, &mcp.StdioTransport{})
}

// NewServer constructs an *mcp.Server with all browser-harness and Jev tools registered.
func NewServer(backend Backend, version string) *mcp.Server {
	if version == "" {
		version = "dev"
	}
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "browser-harness",
		Version: version,
	}, nil)

	registerTools(srv, backend)
	return srv
}

type tabsInput struct {
	Action   string `json:"action,omitempty" jsonschema:"Tab action: list (default), new, switch, or close"`
	URL      string `json:"url,omitempty" jsonschema:"URL to open when action is new"`
	TargetID string `json:"target_id,omitempty" jsonschema:"Target ID for switch or close"`
}

type gotoInput struct {
	URL      string `json:"url" jsonschema:"Destination URL to navigate to"`
	WaitLoad *bool  `json:"wait_load,omitempty" jsonschema:"Wait for Page.loadEventFired (defaults to true)"`
}

type emptyInput struct{}

type clickInput struct {
	Selector string   `json:"selector,omitempty" jsonschema:"CSS selector to scroll into view and click"`
	X        *float64 `json:"x,omitempty" jsonschema:"Viewport X coordinate in CSS pixels"`
	Y        *float64 `json:"y,omitempty" jsonschema:"Viewport Y coordinate in CSS pixels"`
}

type typeInput struct {
	Text       string `json:"text" jsonschema:"Text to type"`
	Selector   string `json:"selector,omitempty" jsonschema:"Optional CSS selector to focus before typing"`
	Clear      bool   `json:"clear,omitempty" jsonschema:"Clear existing input contents before typing"`
	PressEnter bool   `json:"press_enter,omitempty" jsonschema:"Press Enter after typing"`
}

type pressKeyInput struct {
	Key string `json:"key" jsonschema:"Key name (Enter, Tab, Escape, Backspace, ArrowDown, ...) or single character"`
}

type scrollInput struct {
	DeltaX float64 `json:"delta_x,omitempty" jsonschema:"Horizontal scroll delta in CSS pixels"`
	DeltaY float64 `json:"delta_y,omitempty" jsonschema:"Vertical scroll delta in CSS pixels (positive scrolls down)"`
}

type jsInput struct {
	Expression string `json:"expression" jsonschema:"JavaScript expression to evaluate in the active tab"`
}

type screenshotInput struct {
	Format   string `json:"format,omitempty" jsonschema:"Image format: png (default) or jpeg"`
	Quality  int    `json:"quality,omitempty" jsonschema:"JPEG quality 1-100 (default 85)"`
	FullPage bool   `json:"full_page,omitempty" jsonschema:"Capture beyond viewport"`
	MaxWidth int    `json:"max_width,omitempty" jsonschema:"Optional maximum pixel width for downscaling"`
}

type cdpInput struct {
	Method   string         `json:"method" jsonschema:"CDP method name (e.g. Page.reload, DOM.getDocument, Network.enable)"`
	Params   map[string]any `json:"params,omitempty" jsonschema:"Optional CDP command parameters object"`
	TargetID string         `json:"target_id,omitempty" jsonschema:"Optional target ID, or 'browser' for browser-level commands"`
}

type jevRunInput struct {
	Task     string `json:"task" jsonschema:"Natural language browser task for Jev ultrafast agent"`
	StartURL string `json:"start_url,omitempty" jsonschema:"Optional starting URL to navigate to before running"`
	MaxSteps int    `json:"max_steps,omitempty" jsonschema:"Maximum Jev decision steps (default 30)"`
	Provider string `json:"provider,omitempty" jsonschema:"Decision provider: auto (default), vercel, typesafe, or openrouter"`
}

func registerTools(srv *mcp.Server, backend Backend) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "browser_tabs",
		Description: "List, open, switch, or close browser tabs in the active Chrome session.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in tabsInput) (*mcp.CallToolResult, any, error) {
		action := strings.ToLower(strings.TrimSpace(in.Action))
		if action == "" {
			action = "list"
		}
		var out any
		switch action {
		case "list":
			var tabs []harness.TabInfo
			if err := backend.Call(ctx, "tabs.list", nil, &tabs); err != nil {
				return toolError(err)
			}
			out = tabs
		case "new":
			var tab harness.TabInfo
			if err := backend.Call(ctx, "tabs.new", daemon.URLParams{URL: in.URL}, &tab); err != nil {
				return toolError(err)
			}
			out = tab
		case "switch":
			if in.TargetID == "" {
				return toolError(fmt.Errorf("target_id is required for action=switch"))
			}
			var tab harness.TabInfo
			if err := backend.Call(ctx, "tabs.switch", daemon.TargetIDParams{TargetID: in.TargetID}, &tab); err != nil {
				return toolError(err)
			}
			out = tab
		case "close":
			var res map[string]any
			if err := backend.Call(ctx, "tabs.close", daemon.TargetIDParams{TargetID: in.TargetID}, &res); err != nil {
				return toolError(err)
			}
			out = res
		default:
			return toolError(fmt.Errorf("unsupported tabs action %q", in.Action))
		}
		return jsonTextResult(out)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "browser_goto",
		Description: "Navigate the active browser tab to a URL and return updated page info.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in gotoInput) (*mcp.CallToolResult, any, error) {
		waitLoad := true
		if in.WaitLoad != nil {
			waitLoad = *in.WaitLoad
		}
		var info harness.PageInfo
		if err := backend.Call(ctx, "page.goto", daemon.URLParams{URL: in.URL, WaitLoad: waitLoad}, &info); err != nil {
			return toolError(err)
		}
		return jsonTextResult(info)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "browser_page_info",
		Description: "Get URL, title, viewport metrics, and a compact text preview of the active tab.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, any, error) {
		var info harness.PageInfo
		if err := backend.Call(ctx, "page.info", nil, &info); err != nil {
			return toolError(err)
		}
		return jsonTextResult(info)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "browser_click",
		Description: "Click an element by CSS selector or viewport coordinates (x, y) using real CDP mouse events.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in clickInput) (*mcp.CallToolResult, any, error) {
		var res map[string]any
		if err := backend.Call(ctx, "input.click", daemon.ClickParams{
			Selector: in.Selector,
			X:        in.X,
			Y:        in.Y,
		}, &res); err != nil {
			return toolError(err)
		}
		return jsonTextResult(res)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "browser_type",
		Description: "Type text into the focused element or an element matched by CSS selector.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in typeInput) (*mcp.CallToolResult, any, error) {
		var res map[string]any
		if in.Selector != "" {
			if err := backend.Call(ctx, "input.fill", daemon.FillParams{
				Selector: in.Selector,
				Text:     in.Text,
				Clear:    in.Clear,
			}, &res); err != nil {
				return toolError(err)
			}
		} else {
			if err := backend.Call(ctx, "input.type", daemon.TypeParams{Text: in.Text}, &res); err != nil {
				return toolError(err)
			}
		}
		if in.PressEnter {
			if err := backend.Call(ctx, "input.key", daemon.KeyParams{Key: "Enter"}, &res); err != nil {
				return toolError(err)
			}
		}
		return jsonTextResult(res)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "browser_press_key",
		Description: "Dispatch a key press (Enter, Tab, Escape, Backspace, ArrowDown, etc.) to the active tab.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in pressKeyInput) (*mcp.CallToolResult, any, error) {
		var res map[string]any
		if err := backend.Call(ctx, "input.key", daemon.KeyParams{Key: in.Key}, &res); err != nil {
			return toolError(err)
		}
		return jsonTextResult(res)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "browser_scroll",
		Description: "Scroll the active tab by (delta_x, delta_y) CSS pixels using mouseWheel.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in scrollInput) (*mcp.CallToolResult, any, error) {
		var res harness.ScrollResult
		if err := backend.Call(ctx, "input.scroll", daemon.ScrollParams{DeltaX: in.DeltaX, DeltaY: in.DeltaY}, &res); err != nil {
			return toolError(err)
		}
		return jsonTextResult(res)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "browser_js",
		Description: "Evaluate a JavaScript expression in the active tab (supports promises via awaitPromise).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in jsInput) (*mcp.CallToolResult, any, error) {
		var res struct {
			Value json.RawMessage `json:"value"`
		}
		if err := backend.Call(ctx, "page.eval", daemon.EvalParams{Expression: in.Expression}, &res); err != nil {
			return toolError(err)
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(res.Value)}},
		}, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "browser_screenshot",
		Description: "Capture a screenshot of the active tab and return it as image content.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in screenshotInput) (*mcp.CallToolResult, any, error) {
		var res daemon.ScreenshotResult
		if err := backend.Call(ctx, "page.screenshot", daemon.ScreenshotParams{
			Format:   in.Format,
			Quality:  in.Quality,
			FullPage: in.FullPage,
			MaxWidth: in.MaxWidth,
		}, &res); err != nil {
			return toolError(err)
		}
		rawBytes, err := base64.StdEncoding.DecodeString(res.DataBase64)
		if err != nil {
			return toolError(fmt.Errorf("decode screenshot bytes: %w", err))
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.ImageContent{
					Data:     rawBytes,
					MIMEType: res.MIMEType,
				},
				&mcp.TextContent{
					Text: fmt.Sprintf("Captured %s (%d bytes)", res.MIMEType, len(rawBytes)),
				},
			},
		}, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "browser_cdp",
		Description: "Execute any raw Chrome DevTools Protocol (CDP) command directly on the active tab or specified target.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in cdpInput) (*mcp.CallToolResult, any, error) {
		var rawParams json.RawMessage
		if in.Params != nil {
			b, err := json.Marshal(in.Params)
			if err != nil {
				return toolError(err)
			}
			rawParams = b
		}
		var res struct {
			Result json.RawMessage `json:"result"`
		}
		if err := backend.Call(ctx, "cdp.send", daemon.CDPSendParams{
			TargetID: in.TargetID,
			Method:   in.Method,
			Params:   rawParams,
		}, &res); err != nil {
			return toolError(err)
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(res.Result)}},
		}, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "browser_jev_run",
		Description: "Run the ultrafast Jev (System One / Vercel AI Gateway) DOM-table web agent for a multi-step browser task without screenshots.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in jevRunInput) (*mcp.CallToolResult, any, error) {
		var res jev.RunResult
		if err := backend.Call(ctx, "jev.run", daemon.JevRunParams{
			Task:     in.Task,
			StartURL: in.StartURL,
			MaxSteps: in.MaxSteps,
			Provider: in.Provider,
		}, &res); err != nil {
			return toolError(err)
		}
		return jsonTextResult(res)
	})
}

func toolError(err error) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
	}, nil, nil
}

func jsonTextResult(v any) (*mcp.CallToolResult, any, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return toolError(err)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(b)}},
	}, nil, nil
}
