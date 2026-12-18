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
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	encodedPNG := jsonBase64(t, pngBuf.Bytes())

	wsURL := startMockCDPForMCP(t, encodedPNG)

	// Mock System One server for browser_jev_run.
	sysSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "jev-latest",
			"answers": map[string]any{
				"operation": map[string]any{"type": "choice", "choice": "DONE", "confidence": 0.99},
			},
		})
	}))
	defer sysSrv.Close()
	t.Setenv("TYPESAFE_API_KEY", "test-key")
	t.Setenv("TYPESAFE_BASE_URL", sysSrv.URL)

	// Start real daemon on short temp socket path.
	dir, err := os.MkdirTemp("", "bh-mcp-*")
	if err != nil {
		t.Fatal(err)
	}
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
	if dClient == nil {
		t.Fatalf("failed to dial daemon: %v", err)
	}
	defer dClient.Close()

	mcpSrv := mcpserver.NewServer(dClient, "test")
	t1, t2 := mcp.NewInMemoryTransports()

	srvSession, err := mcpSrv.Connect(ctx, t1, nil)
	if err != nil {
		t.Fatalf("mcp server Connect: %v", err)
	}
	defer srvSession.Close()

	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	cliSession, err := mcpClient.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("mcp client Connect: %v", err)
	}
	defer cliSession.Close()

	toolsRes, err := cliSession.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	if len(toolsRes.Tools) != 11 {
		t.Fatalf("expected 11 tools, got %d", len(toolsRes.Tools))
	}

	// 1. browser_page_info
	infoRes, err := cliSession.CallTool(ctx, &mcp.CallToolParams{Name: "browser_page_info"})
	if err != nil || infoRes.IsError {
		t.Fatalf("browser_page_info failed: res=%+v err=%v", infoRes, err)
	}
	txt := infoRes.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(txt, "https://mcp.test") {
		t.Fatalf("unexpected page info text: %s", txt)
	}

	// 2. browser_cdp
	cdpRes, err := cliSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "browser_cdp",
		Arguments: map[string]any{"method": "Custom.echo"},
	})
	if err != nil || cdpRes.IsError {
		t.Fatalf("browser_cdp failed: res=%+v err=%v", cdpRes, err)
	}
	if !strings.Contains(cdpRes.Content[0].(*mcp.TextContent).Text, "Custom.echo") {
		t.Fatalf("unexpected browser_cdp text: %s", cdpRes.Content[0].(*mcp.TextContent).Text)
	}

	// 3. browser_screenshot -> ImageContent has valid PNG bytes
	shotRes, err := cliSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "browser_screenshot",
		Arguments: map[string]any{"format": "png"},
	})
	if err != nil || shotRes.IsError {
		t.Fatalf("browser_screenshot failed: res=%+v err=%v", shotRes, err)
	}
	imgContent, ok := shotRes.Content[0].(*mcp.ImageContent)
	if !ok || imgContent.MIMEType != "image/png" {
		t.Fatalf("expected ImageContent image/png, got %T (%+v)", shotRes.Content[0], shotRes.Content[0])
	}
	if _, _, err := image.Decode(bytes.NewReader(imgContent.Data)); err != nil {
		t.Fatalf("ImageContent.Data is not a valid PNG: %v", err)
	}

	// 4. browser_jev_run
	jevRes, err := cliSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "browser_jev_run",
		Arguments: map[string]any{"task": "Verify page loaded"},
	})
	if err != nil || jevRes.IsError {
		t.Fatalf("browser_jev_run failed: res=%+v err=%v", jevRes, err)
	}
	var runOut jev.RunResult
	if err := json.Unmarshal([]byte(jevRes.Content[0].(*mcp.TextContent).Text), &runOut); err != nil {
		t.Fatalf("decode jev RunResult: %v", err)
	}
	if runOut.Status != "done" {
		t.Fatalf("expected jev status done, got %q", runOut.Status)
	}
}

func jsonBase64(t *testing.T, b []byte) string {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}
