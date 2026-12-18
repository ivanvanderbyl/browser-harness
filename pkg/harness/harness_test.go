package harness_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ivanvanderbyl/browser-harness/pkg/cdp"
	"github.com/ivanvanderbyl/browser-harness/pkg/harness"
)

type mockFrame struct {
	ID        int64           `json:"id,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    any             `json:"result,omitempty"`
	Error     any             `json:"error,omitempty"`
}

func startMockHarnessCDP(t *testing.T, handler func(conn *websocket.Conn, mu *sync.Mutex, msg mockFrame)) *harness.Harness {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn.SetReadLimit(128 << 20)
		defer conn.CloseNow()

		var mu sync.Mutex
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var msg mockFrame
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}
			go handler(conn, &mu, msg)
		}
	}))
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	client, err := cdp.Dial(context.Background(), wsURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return harness.New(client)
}

func reply(conn *websocket.Conn, mu *sync.Mutex, frame mockFrame) {
	b, _ := json.Marshal(frame)
	mu.Lock()
	defer mu.Unlock()
	_ = conn.Write(context.Background(), websocket.MessageText, b)
}

func makeTestPNG(t *testing.T, w, h int) (raw []byte, b64 string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{R: 255, A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes(), base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestTabsAttachSwitchClose(t *testing.T) {
	var attachedTarget string
	h := startMockHarnessCDP(t, func(conn *websocket.Conn, mu *sync.Mutex, msg mockFrame) {
		switch msg.Method {
		case "Target.getTargets":
			reply(conn, mu, mockFrame{
				ID: msg.ID,
				Result: map[string]any{
					"targetInfos": []map[string]any{
						{"targetId": "DEVTOOLS", "type": "page", "url": "devtools://devtools/bundled/inspector.html"},
						{"targetId": "PAGE1", "type": "page", "title": "One", "url": "https://one.test"},
						{"targetId": "PAGE2", "type": "page", "title": "Two", "url": "https://two.test"},
					},
				},
			})
		case "Target.attachToTarget":
			var p struct {
				TargetID string `json:"targetId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			attachedTarget = p.TargetID
			reply(conn, mu, mockFrame{
				ID:     msg.ID,
				Result: map[string]any{"sessionId": "S-" + p.TargetID},
			})
		default:
			reply(conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{}})
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, tid, err := h.ActiveSession(ctx)
	require.NoError(t, err)
	assert.Equal(t, "PAGE1", string(tid))
	assert.Equal(t, "PAGE1", attachedTarget)
	assert.Equal(t, "S-PAGE1", sess.ID())

	_, err = h.SwitchTab(ctx, "PAGE2")
	require.NoError(t, err)
	assert.Equal(t, "PAGE2", string(h.ActiveTargetID()))

	require.NoError(t, h.CloseTab(ctx, "PAGE2"))
	assert.Empty(t, h.ActiveTargetID())
}

func TestGotoLoadRaceAndEvalException(t *testing.T) {
	var pageEnabled bool
	h := startMockHarnessCDP(t, func(conn *websocket.Conn, mu *sync.Mutex, msg mockFrame) {
		switch msg.Method {
		case "Target.getTargets":
			reply(conn, mu, mockFrame{
				ID: msg.ID,
				Result: map[string]any{
					"targetInfos": []map[string]any{{"targetId": "T1", "type": "page", "url": "about:blank"}},
				},
			})
		case "Target.attachToTarget":
			reply(conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{"sessionId": "S1"}})
		case "Page.enable":
			pageEnabled = true
			reply(conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{}})
		case "Page.navigate":
			assert.True(t, pageEnabled, "Page.navigate called before Page.enable")
			reply(conn, mu, mockFrame{
				SessionID: "S1",
				Method:    "Page.loadEventFired",
				Params:    json.RawMessage(`{"timestamp":123.4}`),
			})
			reply(conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{"frameId": "F1"}})
		case "Runtime.evaluate":
			var p struct {
				Expression string `json:"expression"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			if strings.Contains(p.Expression, "throw") {
				reply(conn, mu, mockFrame{
					ID: msg.ID,
					Result: map[string]any{
						"exceptionDetails": map[string]any{
							"exceptionId":  1,
							"text":         "Uncaught",
							"lineNumber":   0,
							"columnNumber": 2,
							"exception":    map[string]any{"description": "Error: boom"},
						},
					},
				})
				return
			}
			reply(conn, mu, mockFrame{
				ID: msg.ID,
				Result: map[string]any{
					"result": map[string]any{
						"type": "object",
						"value": map[string]any{
							"url":              "https://example.com",
							"title":            "Example",
							"viewportWidth":    1280,
							"viewportHeight":   720,
							"interactiveCount": 3,
						},
					},
				},
			})
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	info, err := h.Goto(ctx, "https://example.com", true)
	require.NoError(t, err)
	assert.Equal(t, "https://example.com", info.URL)
	assert.Equal(t, 3, info.InteractiveCount)

	_, err = h.Eval(ctx, "throw new Error('boom')")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Error: boom")
}

func TestInputDispatchAndScreenshotResize(t *testing.T) {
	_, encodedPNG := makeTestPNG(t, 200, 100)

	var seenMethods []string
	var seenMu sync.Mutex

	h := startMockHarnessCDP(t, func(conn *websocket.Conn, mu *sync.Mutex, msg mockFrame) {
		seenMu.Lock()
		seenMethods = append(seenMethods, msg.Method)
		seenMu.Unlock()

		switch msg.Method {
		case "Target.getTargets":
			reply(conn, mu, mockFrame{
				ID: msg.ID,
				Result: map[string]any{
					"targetInfos": []map[string]any{{"targetId": "T1", "type": "page", "url": "https://example.com"}},
				},
			})
		case "Target.attachToTarget":
			reply(conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{"sessionId": "S1"}})
		case "Runtime.evaluate":
			reply(conn, mu, mockFrame{
				ID:     msg.ID,
				Result: map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{"w": 1000, "h": 800}}},
			})
		case "Page.captureScreenshot":
			reply(conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{"data": encodedPNG}})
		default:
			reply(conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{}})
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	require.NoError(t, h.ClickPoint(ctx, 120, 240))
	require.NoError(t, h.PressKey(ctx, "Enter"))
	require.NoError(t, h.Scroll(ctx, 0, 400))

	raw, mimeType, err := h.Screenshot(ctx, harness.ScreenshotOptions{
		Format:   "png",
		MaxWidth: 100,
	})
	require.NoError(t, err)
	assert.Equal(t, "image/png", mimeType)

	decoded, _, err := image.Decode(bytes.NewReader(raw))
	require.NoError(t, err)
	assert.Equal(t, 100, decoded.Bounds().Dx())
	assert.Equal(t, 50, decoded.Bounds().Dy())

	seenMu.Lock()
	defer seenMu.Unlock()
	assert.Contains(t, seenMethods, "Input.dispatchMouseEvent")
	assert.Contains(t, seenMethods, "Input.dispatchKeyEvent")
}
