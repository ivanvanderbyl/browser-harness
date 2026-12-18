package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ivanvanderbyl/browser-harness/internal/chrome"
	"github.com/ivanvanderbyl/browser-harness/internal/daemon"
	"github.com/ivanvanderbyl/browser-harness/internal/mcpserver"
	"github.com/ivanvanderbyl/browser-harness/pkg/jev"
)

type mockFrame struct {
	ID        int64           `json:"id,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    any             `json:"result,omitempty"`
	Error     any             `json:"error,omitempty"`
}

func startMockCDPForMCP(t *testing.T, encodedPNG string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn.SetReadLimit(128 << 20)
		defer conn.CloseNow()

		var mu sync.Mutex
		send := func(f mockFrame) {
			b, _ := json.Marshal(f)
			mu.Lock()
			defer mu.Unlock()
			_ = conn.Write(context.Background(), websocket.MessageText, b)
		}

		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var msg mockFrame
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}
			switch msg.Method {
			case "Target.getTargets":
				send(mockFrame{
					ID: msg.ID,
					Result: map[string]any{
						"targetInfos": []map[string]any{
							{"targetId": "T1", "type": "page", "title": "MCP Page", "url": "https://mcp.test"},
						},
					},
				})
			case "Target.attachToTarget":
				send(mockFrame{ID: msg.ID, Result: map[string]any{"sessionId": "S1"}})
			case "Runtime.evaluate":
				var p struct {
					Expression string `json:"expression"`
				}
				_ = json.Unmarshal(msg.Params, &p)
				if strings.Contains(p.Expression, "controls: controls") {
					send(mockFrame{
						ID: msg.ID,
						Result: map[string]any{
							"result": map[string]any{
								"type": "object",
								"value": map[string]any{
									"url":            "https://mcp.test",
									"title":          "MCP Page",
									"viewportWidth":  1280,
									"viewportHeight": 720,
									"visibleText":    "MCP Page",
									"controls":       []any{},
								},
							},
						},
					})
					continue
				}
				send(mockFrame{
					ID: msg.ID,
					Result: map[string]any{
						"result": map[string]any{
							"type": "object",
							"value": map[string]any{
								"url":              "https://mcp.test",
								"title":            "MCP Page",
								"viewportWidth":    1280,
								"viewportHeight":   720,
								"interactiveCount": 2,
							},
						},
					},
				})
			case "Page.captureScreenshot":
				send(mockFrame{ID: msg.ID, Result: map[string]any{"data": encodedPNG}})
			case "Custom.echo":
				send(mockFrame{ID: msg.ID, Result: map[string]any{"ok": true, "method": "Custom.echo"}})
			case "Bad.method":
				send(mockFrame{ID: msg.ID, Error: map[string]any{"code": -32601, "message": "method not found"}})
			default:
				send(mockFrame{ID: msg.ID, Result: map[string]any{}})
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func TestMCPServerEndToEndOverInMemoryTransport(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.SetRGBA(0, 0, color.RGBA{G: 200, A: 255})
	var pngBuf bytes.Buffer
	require.NoError(t, png.Encode(&pngBuf, img))
	encodedPNG := jsonBase64(t, pngBuf.Bytes())

	wsURL := startMockCDPForMCP(t, encodedPNG)

	// Mock System One server for browser_jev_run (must return valid probabilities matching operation keys).
	sysSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req jev.SystemOneRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		probs := make(map[string]float64, len(req.Questions["operation"].Criteria))
		for k := range req.Questions["operation"].Criteria {
			if k == "DONE" {
				probs[k] = 1.0
			} else {
				probs[k] = 0.0
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "jev-latest",
			"answers": map[string]any{
				"operation": map[string]any{
					"type":          "choice",
					"choice":        "DONE",
					"confidence":    0.99,
					"probabilities": probs,
				},
			},
		})
	}))
	defer sysSrv.Close()
	t.Setenv("TYPESAFE_API_KEY", "test-key")
	t.Setenv("TYPESAFE_BASE_URL", sysSrv.URL)

	dir, err := os.MkdirTemp("", "bh-mcp-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := filepath.Join(dir, "d.sock")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dSrv := daemon.NewServer(daemon.ServerConfig{
		SocketPath: sockPath,
		DiscoverFunc: func(context.Context, chrome.Config) (*chrome.Endpoint, error) {
			return &chrome.Endpoint{WebSocketURL: wsURL, Source: "mock"}, nil
		},
	})
	go func() { _ = dSrv.Start(ctx) }()
	defer dSrv.Shutdown()

	var dClient *daemon.Client
	for range 50 {
		dClient, err = daemon.Dial(ctx, sockPath)
		if err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	require.NotNil(t, dClient)
	defer dClient.Close()

	mcpSrv := mcpserver.NewServer(dClient, "test")
	t1, t2 := mcp.NewInMemoryTransports()

	srvSession, err := mcpSrv.Connect(ctx, t1, nil)
	require.NoError(t, err)
	defer srvSession.Close()

	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	cliSession, err := mcpClient.Connect(ctx, t2, nil)
	require.NoError(t, err)
	defer cliSession.Close()

	toolsRes, err := cliSession.ListTools(ctx, nil)
	require.NoError(t, err)
	assert.Len(t, toolsRes.Tools, 11)

	// 1. browser_page_info
	infoRes, err := cliSession.CallTool(ctx, &mcp.CallToolParams{Name: "browser_page_info"})
	require.NoError(t, err)
	assert.False(t, infoRes.IsError)
	assert.Contains(t, infoRes.Content[0].(*mcp.TextContent).Text, "https://mcp.test")

	// 2. browser_cdp
	cdpRes, err := cliSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "browser_cdp",
		Arguments: map[string]any{"method": "Custom.echo"},
	})
	require.NoError(t, err)
	assert.False(t, cdpRes.IsError)
	assert.Contains(t, cdpRes.Content[0].(*mcp.TextContent).Text, "Custom.echo")

	// 3. browser_screenshot -> ImageContent has valid PNG bytes
	shotRes, err := cliSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "browser_screenshot",
		Arguments: map[string]any{"format": "png"},
	})
	require.NoError(t, err)
	assert.False(t, shotRes.IsError)
	imgContent, ok := shotRes.Content[0].(*mcp.ImageContent)
	require.True(t, ok)
	assert.Equal(t, "image/png", imgContent.MIMEType)
	_, _, err = image.Decode(bytes.NewReader(imgContent.Data))
	require.NoError(t, err)

	// 4. browser_jev_run
	jevRes, err := cliSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "browser_jev_run",
		Arguments: map[string]any{"task": "Verify page loaded"},
	})
	require.NoError(t, err)
	assert.False(t, jevRes.IsError)
	var runOut jev.RunResult
	require.NoError(t, json.Unmarshal([]byte(jevRes.Content[0].(*mcp.TextContent).Text), &runOut))
	assert.Equal(t, "done", runOut.Status)

	// 5. Helper failure returns MCP tool error (IsError: true) and keeps session healthy.
	errRes, err := cliSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "browser_cdp",
		Arguments: map[string]any{"method": "Bad.method"},
	})
	require.NoError(t, err)
	assert.True(t, errRes.IsError)
	assert.Contains(t, errRes.Content[0].(*mcp.TextContent).Text, "method not found")

	// Session remains operational after tool error.
	infoAfter, err := cliSession.CallTool(ctx, &mcp.CallToolParams{Name: "browser_page_info"})
	require.NoError(t, err)
	assert.False(t, infoAfter.IsError)
}

func jsonBase64(t *testing.T, b []byte) string {
	t.Helper()
	raw, err := json.Marshal(b)
	require.NoError(t, err)
	var s string
	require.NoError(t, json.Unmarshal(raw, &s))
	return s
}
