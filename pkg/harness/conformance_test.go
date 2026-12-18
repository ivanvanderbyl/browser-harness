package harness_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ivanvanderbyl/browser-harness/pkg/harness"
)

func TestScreenshotMaxWidthDownsizesAndSkipsSmall(t *testing.T) {
	rawSmall, encodedSmall := makeTestPNG(t, 120, 60)
	_, encodedLarge := makeTestPNG(t, 400, 200)

	var useLarge atomic.Bool
	h := startMockHarnessCDP(t, func(conn *websocket.Conn, mu *sync.Mutex, msg mockFrame) {
		switch msg.Method {
		case "Target.getTargets":
			reply(conn, mu, mockFrame{
				ID:     msg.ID,
				Result: map[string]any{"targetInfos": []map[string]any{{"targetId": "T1", "type": "page", "url": "https://example.com"}}},
			})
		case "Target.attachToTarget":
			reply(conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{"sessionId": "S1"}})
		case "Page.captureScreenshot":
			data := encodedSmall
			if useLarge.Load() {
				data = encodedLarge
			}
			reply(conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{"data": data}})
		}
	})

	ctx := context.Background()

	// Already smaller than MaxWidth: untouched bytes.
	gotSmall, _, err := h.Screenshot(ctx, harness.ScreenshotOptions{Format: "png", MaxWidth: 200})
	require.NoError(t, err)
	assert.Equal(t, rawSmall, gotSmall)

	// Default MaxWidth == 0: no resize even for large image.
	useLarge.Store(true)
	gotOrig, _, err := h.Screenshot(ctx, harness.ScreenshotOptions{Format: "png"})
	require.NoError(t, err)
	imgOrig, _, err := image.Decode(bytes.NewReader(gotOrig))
	require.NoError(t, err)
	assert.Equal(t, 400, imgOrig.Bounds().Dx())

	// MaxWidth == 160: downscales proportionally to 160x80.
	gotResized, _, err := h.Screenshot(ctx, harness.ScreenshotOptions{Format: "png", MaxWidth: 160})
	require.NoError(t, err)
	imgResized, _, err := image.Decode(bytes.NewReader(gotResized))
	require.NoError(t, err)
	assert.Equal(t, 160, imgResized.Bounds().Dx())
	assert.Equal(t, 80, imgResized.Bounds().Dy())
}

func TestPressKeyPhysicalKeyMappingAndNonUSChars(t *testing.T) {
	type dispatchedKey struct {
		Type                  string `json:"type"`
		Key                   string `json:"key"`
		Code                  string `json:"code"`
		WindowsVirtualKeyCode int64  `json:"windowsVirtualKeyCode"`
		Modifiers             int64  `json:"modifiers"`
		Text                  string `json:"text"`
	}

	var mu sync.Mutex
	var events []dispatchedKey

	h := startMockHarnessCDP(t, func(conn *websocket.Conn, wmu *sync.Mutex, msg mockFrame) {
		switch msg.Method {
		case "Target.getTargets":
			reply(conn, wmu, mockFrame{
				ID:     msg.ID,
				Result: map[string]any{"targetInfos": []map[string]any{{"targetId": "T1", "type": "page", "url": "https://example.com"}}},
			})
		case "Target.attachToTarget":
			reply(conn, wmu, mockFrame{ID: msg.ID, Result: map[string]any{"sessionId": "S1"}})
		case "Input.dispatchKeyEvent":
			var p dispatchedKey
			_ = json.Unmarshal(msg.Params, &p)
			mu.Lock()
			events = append(events, p)
			mu.Unlock()
			reply(conn, wmu, mockFrame{ID: msg.ID, Result: map[string]any{}})
		}
	})

	ctx := context.Background()

	// Lowercase 'a' -> KeyA, vk 65, modifiers 0
	require.NoError(t, h.PressKey(ctx, "a"))
	// Uppercase 'A' -> KeyA, vk 65, implicit Shift (8)
	require.NoError(t, h.PressKey(ctx, "A"))
	// Shifted symbol '?' -> Slash, vk 191, Shift (8)
	require.NoError(t, h.PressKey(ctx, "?"))
	// Shortcut Ctrl+a -> Ctrl (2) only, does NOT add Shift
	require.NoError(t, h.PressKeyWithModifiers(ctx, "a", harness.ModifierCtrl))
	// Non-US character 'é' -> claims no US physical Code or VK
	require.NoError(t, h.PressKey(ctx, "é"))
	// Named key 'Escape' -> Escape, vk 27, no text
	require.NoError(t, h.PressKey(ctx, "Escape"))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, events, 12) // 6 keyDown + 6 keyUp

	// 'a'
	assert.Equal(t, "KeyA", events[0].Code)
	assert.Equal(t, int64(65), events[0].WindowsVirtualKeyCode)
	assert.Equal(t, int64(0), events[0].Modifiers)

	// 'A'
	assert.Equal(t, "KeyA", events[2].Code)
	assert.Equal(t, int64(65), events[2].WindowsVirtualKeyCode)
	assert.Equal(t, harness.ModifierShift, events[2].Modifiers)

	// '?'
	assert.Equal(t, "Slash", events[4].Code)
	assert.Equal(t, int64(191), events[4].WindowsVirtualKeyCode)
	assert.Equal(t, harness.ModifierShift, events[4].Modifiers)

	// Ctrl+a
	assert.Equal(t, harness.ModifierCtrl, events[6].Modifiers)

	// 'é'
	assert.Equal(t, "é", events[8].Key)
	assert.Empty(t, events[8].Code)
	assert.Equal(t, int64(0), events[8].WindowsVirtualKeyCode)

	// Escape
	assert.Equal(t, "Escape", events[10].Code)
	assert.Equal(t, int64(27), events[10].WindowsVirtualKeyCode)
	assert.Empty(t, events[10].Text)
}

func TestWaitForElementVisibleAndTimeout(t *testing.T) {
	var checks atomic.Int32
	var lastExpr string
	var exprMu sync.Mutex

	h := startMockHarnessCDP(t, func(conn *websocket.Conn, mu *sync.Mutex, msg mockFrame) {
		switch msg.Method {
		case "Target.getTargets":
			reply(conn, mu, mockFrame{
				ID:     msg.ID,
				Result: map[string]any{"targetInfos": []map[string]any{{"targetId": "T1", "type": "page", "url": "https://example.com"}}},
			})
		case "Target.attachToTarget":
			reply(conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{"sessionId": "S1"}})
		case "Runtime.evaluate":
			var p struct {
				Expression string `json:"expression"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			exprMu.Lock()
			lastExpr = p.Expression
			exprMu.Unlock()

			ready := checks.Add(1) >= 2
			reply(conn, mu, mockFrame{
				ID:     msg.ID,
				Result: map[string]any{"result": map[string]any{"type": "boolean", "value": ready}},
			})
		}
	})

	found, err := h.WaitForElement(context.Background(), "#ready", true, time.Second)
	require.NoError(t, err)
	assert.True(t, found)

	exprMu.Lock()
	assert.Contains(t, lastExpr, "checkVisibility")
	exprMu.Unlock()

	// Never becomes visible -> returns false, nil on timeout.
	checks.Store(-1000)
	found, err = h.WaitForElement(context.Background(), "#missing", false, 80*time.Millisecond)
	require.NoError(t, err)
	assert.False(t, found)
}

func TestWaitForNetworkIdleActiveSessionFiltering(t *testing.T) {
	h := startMockHarnessCDP(t, func(conn *websocket.Conn, mu *sync.Mutex, msg mockFrame) {
		switch msg.Method {
		case "Target.getTargets":
			reply(conn, mu, mockFrame{
				ID:     msg.ID,
				Result: map[string]any{"targetInfos": []map[string]any{{"targetId": "T1", "type": "page", "url": "https://example.com"}}},
			})
		case "Target.attachToTarget":
			reply(conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{"sessionId": "S1"}})
		case "Network.enable":
			reply(conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{}})
			// Noise on another session S2 (must NOT keep S1 waiting).
			reply(conn, mu, mockFrame{
				SessionID: "S2",
				Method:    "Network.requestWillBeSent",
				Params:    json.RawMessage(`{"requestId":"other-tab-req"}`),
			})
			// Inflight request on active session S1 that finishes after 40ms.
			reply(conn, mu, mockFrame{
				SessionID: "S1",
				Method:    "Network.requestWillBeSent",
				Params:    json.RawMessage(`{"requestId":"r1"}`),
			})
			time.Sleep(40 * time.Millisecond)
			reply(conn, mu, mockFrame{
				SessionID: "S1",
				Method:    "Network.loadingFinished",
				Params:    json.RawMessage(`{"requestId":"r1"}`),
			})
		}
	})

	idle, err := h.WaitForNetworkIdle(context.Background(), 60*time.Millisecond, time.Second)
	require.NoError(t, err)
	assert.True(t, idle)
}

func TestScrollAlwaysSendsBothDeltaXAndDeltaY(t *testing.T) {
	var mu sync.Mutex
	var rawParams []map[string]any
	var evalCount atomic.Int32

	h := startMockHarnessCDP(t, func(conn *websocket.Conn, wmu *sync.Mutex, msg mockFrame) {
		switch msg.Method {
		case "Target.getTargets":
			reply(conn, wmu, mockFrame{
				ID:     msg.ID,
				Result: map[string]any{"targetInfos": []map[string]any{{"targetId": "T1", "type": "page", "url": "https://example.com"}}},
			})
		case "Target.attachToTarget":
			reply(conn, wmu, mockFrame{ID: msg.ID, Result: map[string]any{"sessionId": "S1"}})
		case "Runtime.evaluate":
			n := evalCount.Add(1)
			val := map[string]any{"url": "https://example.com", "w": 800, "h": 600, "scrollX": 0, "scrollY": 0, "scrollHeight": 2000}
			switch n {
			case 2:
				val["scrollY"] = 400
			case 4:
				val["scrollX"] = 200
			}
			reply(conn, wmu, mockFrame{
				ID:     msg.ID,
				Result: map[string]any{"result": map[string]any{"type": "object", "value": val}},
			})
		case "Input.dispatchMouseEvent":
			var p map[string]any
			_ = json.Unmarshal(msg.Params, &p)
			mu.Lock()
			rawParams = append(rawParams, p)
			mu.Unlock()
			reply(conn, wmu, mockFrame{ID: msg.ID, Result: map[string]any{}})
		}
	})

	ctx := context.Background()
	res1, err := h.ScrollInfo(ctx, 0, 400)
	require.NoError(t, err)
	assert.Equal(t, float64(400), res1.ScrollY)

	res2, err := h.ScrollInfo(ctx, 200, 0)
	require.NoError(t, err)
	assert.Equal(t, float64(200), res2.ScrollX)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, rawParams, 2)

	for i, p := range rawParams {
		assert.Equal(t, "mouseWheel", p["type"], "call %d", i)
		assert.Contains(t, p, "deltaX", "call %d must include deltaX even when 0", i)
		assert.Contains(t, p, "deltaY", "call %d must include deltaY even when 0", i)
	}
	assert.Equal(t, float64(0), rawParams[0]["deltaX"])
	assert.Equal(t, float64(400), rawParams[0]["deltaY"])
	assert.Equal(t, float64(200), rawParams[1]["deltaX"])
	assert.Equal(t, float64(0), rawParams[1]["deltaY"])
}

func TestScrollFallsBackToScrollByWhenUnchanged(t *testing.T) {
	var sawScrollBy atomic.Bool

	h := startMockHarnessCDP(t, func(conn *websocket.Conn, wmu *sync.Mutex, msg mockFrame) {
		switch msg.Method {
		case "Target.getTargets":
			reply(conn, wmu, mockFrame{
				ID:     msg.ID,
				Result: map[string]any{"targetInfos": []map[string]any{{"targetId": "T1", "type": "page", "url": "https://example.com"}}},
			})
		case "Target.attachToTarget":
			reply(conn, wmu, mockFrame{ID: msg.ID, Result: map[string]any{"sessionId": "S1"}})
		case "Runtime.evaluate":
			var p struct {
				Expression string `json:"expression"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			val := map[string]any{"url": "https://example.com", "w": 800, "h": 600, "scrollX": 0, "scrollY": 0, "scrollHeight": 2000}
			if strings.Contains(p.Expression, "window.scrollBy") {
				sawScrollBy.Store(true)
				val["scrollY"] = 400
			}
			reply(conn, wmu, mockFrame{
				ID:     msg.ID,
				Result: map[string]any{"result": map[string]any{"type": "object", "value": val}},
			})
		case "Input.dispatchMouseEvent":
			reply(conn, wmu, mockFrame{ID: msg.ID, Result: map[string]any{}})
		}
	})

	res, err := h.ScrollInfo(context.Background(), 0, 400)
	require.NoError(t, err)
	assert.True(t, sawScrollBy.Load(), "expected scrollBy fallback when mouseWheel left scrollY unchanged")
	assert.Equal(t, float64(400), res.ScrollY)
}

func TestActiveSessionPrefersVisibleTab(t *testing.T) {
	h := startMockHarnessCDP(t, func(conn *websocket.Conn, wmu *sync.Mutex, msg mockFrame) {
		switch msg.Method {
		case "Target.getTargets":
			reply(conn, wmu, mockFrame{
				ID: msg.ID,
				Result: map[string]any{
					"targetInfos": []map[string]any{
						{"targetId": "TAB_BG", "type": "page", "url": "https://background.test"},
						{"targetId": "TAB_FG", "type": "page", "url": "https://foreground.test"},
					},
				},
			})
		case "Target.attachToTarget":
			var p struct {
				TargetID string `json:"targetId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			reply(conn, wmu, mockFrame{ID: msg.ID, Result: map[string]any{"sessionId": "S-" + p.TargetID}})
		case "Runtime.evaluate":
			isVisible := msg.SessionID == "S-TAB_FG"
			reply(conn, wmu, mockFrame{
				ID:     msg.ID,
				Result: map[string]any{"result": map[string]any{"type": "boolean", "value": isVisible}},
			})
		default:
			reply(conn, wmu, mockFrame{ID: msg.ID, Result: map[string]any{}})
		}
	})

	sess, tid, err := h.ActiveSession(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "TAB_FG", string(tid))
	assert.Equal(t, "S-TAB_FG", sess.ID())
}
