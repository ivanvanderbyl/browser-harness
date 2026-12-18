package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	cdpc "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/input"
)

// ClickPoint dispatches a real mouse move, press, and release at CSS viewport coordinates (x, y).
func (h *Harness) ClickPoint(ctx context.Context, x, y float64) error {
	sess, _, err := h.ActiveSession(ctx)
	if err != nil {
		return err
	}
	if _, err := cdpc.Call(ctx, sess, input.DispatchMouseEvent, input.DispatchMouseEventParams{
		Type: input.DispatchMouseEventTypeMouseMoved,
		X:    x,
		Y:    y,
	}); err != nil {
		return fmt.Errorf("mouseMoved: %w", err)
	}
	if _, err := cdpc.Call(ctx, sess, input.DispatchMouseEvent, input.DispatchMouseEventParams{
		Type:       input.DispatchMouseEventTypeMousePressed,
		X:          x,
		Y:          y,
		Button:     input.MouseButtonLeft,
		Buttons:    1,
		ClickCount: 1,
	}); err != nil {
		return fmt.Errorf("mousePressed: %w", err)
	}
	if _, err := cdpc.Call(ctx, sess, input.DispatchMouseEvent, input.DispatchMouseEventParams{
		Type:       input.DispatchMouseEventTypeMouseReleased,
		X:          x,
		Y:          y,
		Button:     input.MouseButtonLeft,
		Buttons:    0,
		ClickCount: 1,
	}); err != nil {
		return fmt.Errorf("mouseReleased: %w", err)
	}
	return nil
}

// ClickSelector scrolls selector into view and dispatches a real click at its center.
func (h *Harness) ClickSelector(ctx context.Context, selector string) error {
	pt, err := h.scrollSelectorIntoView(ctx, selector)
	if err != nil {
		return err
	}
	return h.ClickPoint(ctx, pt.x, pt.y)
}

// Hover moves the pointer to CSS viewport coordinates (x, y).
func (h *Harness) Hover(ctx context.Context, x, y float64) error {
	sess, _, err := h.ActiveSession(ctx)
	if err != nil {
		return err
	}
	_, err = cdpc.Call(ctx, sess, input.DispatchMouseEvent, input.DispatchMouseEventParams{
		Type: input.DispatchMouseEventTypeMouseMoved,
		X:    x,
		Y:    y,
	})
	return err
}

// Type inserts text into the currently focused element via Input.insertText.
func (h *Harness) Type(ctx context.Context, text string) error {
	sess, _, err := h.ActiveSession(ctx)
	if err != nil {
		return err
	}
	_, err = cdpc.Call(ctx, sess, input.InsertText, input.InsertTextParams{
		Text: text,
	})
	if err != nil {
		return fmt.Errorf("Input.insertText: %w", err)
	}
	return nil
}

// Fill focuses selector, optionally clears existing text, and inserts text.
func (h *Harness) Fill(ctx context.Context, selector, text string, clear bool) error {
	if err := h.ClickSelector(ctx, selector); err != nil {
		return err
	}
	if clear {
		selJSON, _ := json.Marshal(selector)
		expr := fmt.Sprintf(`(() => {
			const el = document.querySelector(%s);
			if (!el) return false;
			el.focus();
			if ('value' in el) {
				el.value = '';
				el.dispatchEvent(new Event('input', { bubbles: true }));
			} else if (el.isContentEditable) {
				el.textContent = '';
				el.dispatchEvent(new Event('input', { bubbles: true }));
			}
			return true;
		})()`, selJSON)
		if _, err := h.Eval(ctx, expr); err != nil {
			return err
		}
	}
	if text == "" {
		return nil
	}
	return h.Type(ctx, text)
}

const (
	ModifierAlt   int64 = 1
	ModifierCtrl  int64 = 2
	ModifierMeta  int64 = 4
	ModifierShift int64 = 8
)

type keySpec struct {
	key   string
	code  string
	vk    int64
	text  string
	shift bool
}

var namedKeys = map[string]keySpec{
	"enter":      {key: "Enter", code: "Enter", vk: 13, text: "\r"},
	"return":     {key: "Enter", code: "Enter", vk: 13, text: "\r"},
	"tab":        {key: "Tab", code: "Tab", vk: 9},
	"escape":     {key: "Escape", code: "Escape", vk: 27},
	"esc":        {key: "Escape", code: "Escape", vk: 27},
	"backspace":  {key: "Backspace", code: "Backspace", vk: 8},
	"delete":     {key: "Delete", code: "Delete", vk: 46},
	"space":      {key: " ", code: "Space", vk: 32, text: " "},
	" ":          {key: " ", code: "Space", vk: 32, text: " "},
	"arrowup":    {key: "ArrowUp", code: "ArrowUp", vk: 38},
	"up":         {key: "ArrowUp", code: "ArrowUp", vk: 38},
	"arrowdown":  {key: "ArrowDown", code: "ArrowDown", vk: 40},
	"down":       {key: "ArrowDown", code: "ArrowDown", vk: 40},
	"arrowleft":  {key: "ArrowLeft", code: "ArrowLeft", vk: 37},
	"left":       {key: "ArrowLeft", code: "ArrowLeft", vk: 37},
	"arrowright": {key: "ArrowRight", code: "ArrowRight", vk: 39},
	"right":      {key: "ArrowRight", code: "ArrowRight", vk: 39},
	"home":       {key: "Home", code: "Home", vk: 36},
	"end":        {key: "End", code: "End", vk: 35},
	"pageup":     {key: "PageUp", code: "PageUp", vk: 33},
	"pagedown":   {key: "PageDown", code: "PageDown", vk: 34},
}

var usSymbolKeys = map[rune]keySpec{
	'-':  {key: "-", code: "Minus", vk: 189, text: "-"},
	'_':  {key: "_", code: "Minus", vk: 189, text: "_", shift: true},
	'=':  {key: "=", code: "Equal", vk: 187, text: "="},
	'+':  {key: "+", code: "Equal", vk: 187, text: "+", shift: true},
	'[':  {key: "[", code: "BracketLeft", vk: 219, text: "["},
	'{':  {key: "{", code: "BracketLeft", vk: 219, text: "{", shift: true},
	']':  {key: "]", code: "BracketRight", vk: 221, text: "]"},
	'}':  {key: "}", code: "BracketRight", vk: 221, text: "}", shift: true},
	'\\': {key: "\\", code: "Backslash", vk: 220, text: "\\"},
	'|':  {key: "|", code: "Backslash", vk: 220, text: "|", shift: true},
	';':  {key: ";", code: "Semicolon", vk: 186, text: ";"},
	':':  {key: ":", code: "Semicolon", vk: 186, text: ":", shift: true},
	'\'': {key: "'", code: "Quote", vk: 222, text: "'"},
	'"':  {key: "\"", code: "Quote", vk: 222, text: "\"", shift: true},
	',':  {key: ",", code: "Comma", vk: 188, text: ","},
	'<':  {key: "<", code: "Comma", vk: 188, text: "<", shift: true},
	'.':  {key: ".", code: "Period", vk: 190, text: "."},
	'>':  {key: ">", code: "Period", vk: 190, text: ">", shift: true},
	'/':  {key: "/", code: "Slash", vk: 191, text: "/"},
	'?':  {key: "?", code: "Slash", vk: 191, text: "?", shift: true},
	'`':  {key: "`", code: "Backquote", vk: 192, text: "`"},
	'~':  {key: "~", code: "Backquote", vk: 192, text: "~", shift: true},
	'!':  {key: "!", code: "Digit1", vk: 49, text: "!", shift: true},
	'@':  {key: "@", code: "Digit2", vk: 50, text: "@", shift: true},
	'#':  {key: "#", code: "Digit3", vk: 51, text: "#", shift: true},
	'$':  {key: "$", code: "Digit4", vk: 52, text: "$", shift: true},
	'%':  {key: "%", code: "Digit5", vk: 53, text: "%", shift: true},
	'^':  {key: "^", code: "Digit6", vk: 54, text: "^", shift: true},
	'&':  {key: "&", code: "Digit7", vk: 55, text: "&", shift: true},
	'*':  {key: "*", code: "Digit8", vk: 56, text: "*", shift: true},
	'(':  {key: "(", code: "Digit9", vk: 57, text: "(", shift: true},
	')':  {key: ")", code: "Digit0", vk: 48, text: ")", shift: true},
}

// PressKey dispatches keyDown and keyUp events for a named key or single character.
func (h *Harness) PressKey(ctx context.Context, key string) error {
	return h.PressKeyWithModifiers(ctx, key, 0)
}

// PressKeyWithModifiers dispatches keyDown and keyUp events with an explicit modifier bitmask
// (Alt=1, Ctrl=2, Meta=4, Shift=8).
func (h *Harness) PressKeyWithModifiers(ctx context.Context, key string, modifiers int64) error {
	sess, _, err := h.ActiveSession(ctx)
	if err != nil {
		return err
	}
	spec, ok := resolveKeySpec(key)
	if !ok {
		return fmt.Errorf("unsupported key %q", key)
	}

	effModifiers := modifiers
	// Only add Shift implicitly for shifted characters when no shortcut modifiers are already active.
	if spec.shift && modifiers == 0 {
		effModifiers |= ModifierShift
	}

	down := input.DispatchKeyEventParams{
		Type:                  input.DispatchKeyEventTypeKeyDown,
		Modifiers:             effModifiers,
		Key:                   spec.key,
		Code:                  spec.code,
		WindowsVirtualKeyCode: spec.vk,
		NativeVirtualKeyCode:  spec.vk,
		Text:                  spec.text,
		UnmodifiedText:        spec.text,
	}
	if _, err := cdpc.Call(ctx, sess, input.DispatchKeyEvent, down); err != nil {
		return fmt.Errorf("keyDown %q: %w", key, err)
	}
	up := input.DispatchKeyEventParams{
		Type:                  input.DispatchKeyEventTypeKeyUp,
		Modifiers:             effModifiers,
		Key:                   spec.key,
		Code:                  spec.code,
		WindowsVirtualKeyCode: spec.vk,
		NativeVirtualKeyCode:  spec.vk,
	}
	if _, err := cdpc.Call(ctx, sess, input.DispatchKeyEvent, up); err != nil {
		return fmt.Errorf("keyUp %q: %w", key, err)
	}
	return nil
}

func resolveKeySpec(k string) (keySpec, bool) {
	if spec, ok := namedKeys[strings.ToLower(strings.TrimSpace(k))]; ok {
		return spec, true
	}
	if utf8.RuneCountInString(k) != 1 {
		return keySpec{}, false
	}
	r, _ := utf8.DecodeRuneInString(k)
	switch {
	case r >= 'a' && r <= 'z':
		upper := r - 'a' + 'A'
		return keySpec{key: k, code: "Key" + string(upper), vk: int64(upper), text: k}, true
	case r >= 'A' && r <= 'Z':
		return keySpec{key: k, code: "Key" + k, vk: int64(r), text: k, shift: true}, true
	case r >= '0' && r <= '9':
		return keySpec{key: k, code: "Digit" + k, vk: int64(r), text: k}, true
	}
	if spec, ok := usSymbolKeys[r]; ok {
		return spec, true
	}
	// Non-US characters: do not claim a physical US keyboard code or virtual key code.
	return keySpec{key: k, text: k}, true
}

// ScrollResult describes the active tab's scroll position after a Scroll operation.
type ScrollResult struct {
	TargetID     string  `json:"targetId"`
	URL          string  `json:"url"`
	ScrollX      float64 `json:"scrollX"`
	ScrollY      float64 `json:"scrollY"`
	ScrollHeight float64 `json:"scrollHeight"`
}

type mouseWheelParams struct {
	Type   input.DispatchMouseEventType `json:"type"`
	X      float64                      `json:"x"`
	Y      float64                      `json:"y"`
	DeltaX float64                      `json:"deltaX"`
	DeltaY float64                      `json:"deltaY"`
}

const scrollStateExpr = `(() => ({
  url: location.href,
  w: window.innerWidth || 800,
  h: window.innerHeight || 600,
  scrollX: window.scrollX || 0,
  scrollY: window.scrollY || 0,
  scrollHeight: Math.max(
    document.documentElement ? document.documentElement.scrollHeight : 0,
    document.body ? document.body.scrollHeight : 0
  )
}))()`

// Scroll dispatches a mouseWheel event at the center of the viewport (with scrollBy fallback if unfocused).
func (h *Harness) Scroll(ctx context.Context, dx, dy float64) error {
	_, err := h.ScrollInfo(ctx, dx, dy)
	return err
}

// ScrollInfo scrolls the active tab by (dx, dy) and returns the resulting scroll position.
func (h *Harness) ScrollInfo(ctx context.Context, dx, dy float64) (*ScrollResult, error) {
	sess, tid, err := h.ActiveSession(ctx)
	if err != nil {
		return nil, err
	}

	type scrollState struct {
		URL          string  `json:"url"`
		W            float64 `json:"w"`
		H            float64 `json:"h"`
		ScrollX      float64 `json:"scrollX"`
		ScrollY      float64 `json:"scrollY"`
		ScrollHeight float64 `json:"scrollHeight"`
	}

	before := scrollState{W: 800, H: 600}
	_ = h.EvalInto(ctx, scrollStateExpr, &before)
	if before.W <= 0 {
		before.W = 800
	}
	if before.H <= 0 {
		before.H = 600
	}

	// Send explicit deltaX and deltaY without omitempty/omitzero: Chrome rejects mouseWheel if either key is omitted.
	if err := sess.Call(ctx, input.CommandDispatchMouseEvent, mouseWheelParams{
		Type:   input.DispatchMouseEventTypeMouseWheel,
		X:      before.W / 2,
		Y:      before.H / 2,
		DeltaX: dx,
		DeltaY: dy,
	}, nil); err != nil {
		return nil, fmt.Errorf("mouseWheel: %w", err)
	}

	// Give Blink a brief tick to commit wheel scroll before checking scrollY.
	select {
	case <-time.After(30 * time.Millisecond):
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	after := before
	_ = h.EvalInto(ctx, scrollStateExpr, &after)

	if (dx != 0 || dy != 0) && after.ScrollX == before.ScrollX && after.ScrollY == before.ScrollY {
		fallbackExpr := fmt.Sprintf(`((dx, dy, cx, cy) => {
			const bx = window.scrollX || 0, by = window.scrollY || 0;
			window.scrollBy({ left: dx, top: dy, behavior: 'instant' });
			let sx = window.scrollX || 0, sy = window.scrollY || 0;
			let sh = Math.max(
				document.documentElement ? document.documentElement.scrollHeight : 0,
				document.body ? document.body.scrollHeight : 0
			);
			if (sx === bx && sy === by) {
				let el = document.elementFromPoint(cx, cy);
				while (el && el !== document.documentElement) {
					const st = getComputedStyle(el);
					const canY = (st.overflowY === 'auto' || st.overflowY === 'scroll') && el.scrollHeight > el.clientHeight;
					const canX = (st.overflowX === 'auto' || st.overflowX === 'scroll') && el.scrollWidth > el.clientWidth;
					if (canY || canX) {
						const prevTop = el.scrollTop, prevLeft = el.scrollLeft;
						el.scrollBy({ left: dx, top: dy, behavior: 'instant' });
						if (el.scrollTop !== prevTop || el.scrollLeft !== prevLeft) {
							sx = el.scrollLeft;
							sy = el.scrollTop;
							sh = el.scrollHeight;
							break;
						}
					}
					el = el.parentElement;
				}
			}
			return { url: location.href, scrollX: sx, scrollY: sy, scrollHeight: sh };
		})(%v, %v, %v, %v)`, dx, dy, before.W/2, before.H/2)

		var fb scrollState
		if err := h.EvalInto(ctx, fallbackExpr, &fb); err == nil {
			after.URL = fb.URL
			after.ScrollX = fb.ScrollX
			after.ScrollY = fb.ScrollY
			after.ScrollHeight = fb.ScrollHeight
		}
	}

	return &ScrollResult{
		TargetID:     string(tid),
		URL:          after.URL,
		ScrollX:      after.ScrollX,
		ScrollY:      after.ScrollY,
		ScrollHeight: after.ScrollHeight,
	}, nil
}

// UploadFiles sets file paths on an <input type="file"> matching selector via DOM.setFileInputFiles.
func (h *Harness) UploadFiles(ctx context.Context, selector string, files []string) error {
	sess, _, err := h.ActiveSession(ctx)
	if err != nil {
		return err
	}
	depth := int64(1)
	doc, err := cdpc.Call(ctx, sess, dom.GetDocument, dom.GetDocumentParams{Depth: &depth})
	if err != nil {
		return fmt.Errorf("DOM.getDocument: %w", err)
	}
	if doc.Root == nil {
		return fmt.Errorf("DOM.getDocument returned nil root")
	}
	q, err := cdpc.Call(ctx, sess, dom.QuerySelector, dom.QuerySelectorParams{
		NodeID:   doc.Root.NodeID,
		Selector: selector,
	})
	if err != nil {
		return fmt.Errorf("DOM.querySelector(%q): %w", selector, err)
	}
	if q.NodeID == 0 {
		return fmt.Errorf("element not found for selector %q", selector)
	}
	if _, err := cdpc.Call(ctx, sess, dom.SetFileInputFiles, dom.SetFileInputFilesParams{
		NodeID: q.NodeID,
		Files:  files,
	}); err != nil {
		return fmt.Errorf("DOM.setFileInputFiles: %w", err)
	}
	return nil
}

type point2D struct {
	x float64
	y float64
}

func (h *Harness) scrollSelectorIntoView(ctx context.Context, selector string) (point2D, error) {
	selJSON, err := json.Marshal(selector)
	if err != nil {
		return point2D{}, err
	}
	expr := fmt.Sprintf(`(() => {
		const el = document.querySelector(%s);
		if (!el) return null;
		el.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' });
		const r = el.getBoundingClientRect();
		return { x: r.left + r.width / 2, y: r.top + r.height / 2, w: r.width, h: r.height };
	})()`, selJSON)

	var res *struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
		W float64 `json:"w"`
		H float64 `json:"h"`
	}
	if err := h.EvalInto(ctx, expr, &res); err != nil {
		return point2D{}, err
	}
	if res == nil {
		return point2D{}, fmt.Errorf("element not found for selector %q", selector)
	}
	if res.W <= 0 || res.H <= 0 {
		return point2D{}, fmt.Errorf("element %q has zero size (%gx%g)", selector, res.W, res.H)
	}
	return point2D{x: res.X, y: res.Y}, nil
}
