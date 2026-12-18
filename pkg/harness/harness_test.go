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
	if err != nil {
		t.Fatalf("cdp.Dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return harness.New(client)
}

func reply(conn *websocket.Conn, mu *sync.Mutex, frame mockFrame) {
	b, _ := json.Marshal(frame)
	mu.Lock()
	defer mu.Unlock()
	_ = conn.Write(context.Background(), websocket.MessageText, b)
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
		case "Target.activateTarget":
			reply(conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{}})
		case "Target.closeTarget":
			reply(conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{"success": true}})
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, tid, err := h.ActiveSession(ctx)
	if err != nil {
		t.Fatalf("ActiveSession failed: %v", err)
	}
	if tid != "PAGE1" || attachedTarget != "PAGE1" || sess.ID() != "S-PAGE1" {
		t.Fatalf("expected PAGE1 (skipping devtools://), got tid=%s attached=%s sess=%s", tid, attachedTarget, sess.ID())
	}

	if _, err := h.SwitchTab(ctx, "PAGE2"); err != nil {
		t.Fatalf("SwitchTab failed: %v", err)
	}
	if h.ActiveTargetID() != "PAGE2" {
		t.Fatalf("expected active PAGE2, got %s", h.ActiveTargetID())
	}

	if err := h.CloseTab(ctx, "PAGE2"); err != nil {
		t.Fatalf("CloseTab failed: %v", err)
	}
	if h.ActiveTargetID() != "" {
		t.Fatalf("expected active target cleared after close, got %s", h.ActiveTargetID())
	}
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
			if !pageEnabled {
				t.Errorf("Page.navigate called before Page.enable")
			}
			// Emit loadEventFired immediately before/with response to test pre-subscription.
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
	if err != nil {
		t.Fatalf("Goto failed: %v", err)
	}
	if info.URL != "https://example.com" || info.InteractiveCount != 3 {
		t.Fatalf("unexpected PageInfo: %+v", info)
	}

	_, err = h.Eval(ctx, "throw new Error('boom')")
	if err == nil || !strings.Contains(err.Error(), "Error: boom") {
		t.Fatalf("expected formatted JS exception, got %v", err)
	}
}

func TestInputDispatchAndScreenshotResize(t *testing.T) {
	// Generate a 200x100 PNG image to test MaxWidth downscaling.
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for y := range 100 {
		for x := range 200 {
			img.SetRGBA(x, y, color.RGBA{R: 255, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	encodedPNG := base64.StdEncoding.EncodeToString(pngBuf.Bytes())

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

	if err := h.ClickPoint(ctx, 120, 240); err != nil {
		t.Fatalf("ClickPoint failed: %v", err)
	}
	if err := h.PressKey(ctx, "Enter"); err != nil {
		t.Fatalf("PressKey failed: %v", err)
	}
	if err := h.Scroll(ctx, 0, 400); err != nil {
		t.Fatalf("Scroll failed: %v", err)
	}

	raw, mimeType, err := h.Screenshot(ctx, harness.ScreenshotOptions{
		Format:   "png",
		MaxWidth: 100,
	})
	if err != nil {
		t.Fatalf("Screenshot failed: %v", err)
	}
	if mimeType != "image/png" {
		t.Fatalf("expected image/png, got %s", mimeType)
	}
	decoded, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode resized screenshot: %v", err)
	}
	if decoded.Bounds().Dx() != 100 || decoded.Bounds().Dy() != 50 {
		t.Fatalf("expected resized 100x50, got %dx%d", decoded.Bounds().Dx(), decoded.Bounds().Dy())
	}

	seenMu.Lock()
	joined := strings.Join(seenMethods, ",")
	seenMu.Unlock()
	if !strings.Contains(joined, "Input.dispatchMouseEvent") || !strings.Contains(joined, "Input.dispatchKeyEvent") {
		t.Fatalf("expected mouse and key dispatches, saw %s", joined)
	}
}
