package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	cdpc "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/cdp/jsonv2"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"

	"github.com/ivanvanderbyl/browser-harness/pkg/cdp"
)

const defaultLoadTimeout = 15 * time.Second

// PageInfo summarizes the active page state.
type PageInfo struct {
	TargetID         string  `json:"targetId"`
	URL              string  `json:"url"`
	Title            string  `json:"title"`
	ViewportWidth    float64 `json:"viewportWidth"`
	ViewportHeight   float64 `json:"viewportHeight"`
	ScrollX          float64 `json:"scrollX"`
	ScrollY          float64 `json:"scrollY"`
	ScrollHeight     float64 `json:"scrollHeight"`
	TextPreview      string  `json:"textPreview"`
	InteractiveCount int     `json:"interactiveCount"`
}

// Goto navigates the active tab to url and optionally waits for Page.loadEventFired.
func (h *Harness) Goto(ctx context.Context, url string, waitLoad bool) (*PageInfo, error) {
	sess, _, err := h.ActiveSession(ctx)
	if err != nil {
		return nil, err
	}
	if err := h.ensurePageEnabled(ctx, sess); err != nil {
		return nil, err
	}

	var (
		loadCancel context.CancelFunc
		loadSeq    func(yield func(page.EventLoadEventFired, error) bool)
	)
	if waitLoad {
		loadCtx, cancel := context.WithTimeout(ctx, defaultLoadTimeout)
		loadCancel = cancel
		loadSeq = cdpc.Events(loadCtx, sess, page.LoadEventFired)
	}
	if loadCancel != nil {
		defer loadCancel()
	}

	navRes, err := cdpc.Call(ctx, sess, page.Navigate, page.NavigateParams{URL: url})
	if err != nil {
		return nil, fmt.Errorf("Page.navigate: %w", err)
	}
	if navRes.ErrorText != "" {
		return nil, fmt.Errorf("navigation failed: %s", navRes.ErrorText)
	}

	if waitLoad && loadSeq != nil {
		for _, err := range loadSeq {
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
			}
			break
		}
	}

	return h.PageInfo(ctx)
}

// WaitLoad waits for the next Page.loadEventFired on the active tab (or until timeout).
func (h *Harness) WaitLoad(ctx context.Context, timeout time.Duration) error {
	sess, _, err := h.ActiveSession(ctx)
	if err != nil {
		return err
	}
	return waitSessionLoad(ctx, sess, timeout)
}

// WaitForElement polls for selector to exist (and optionally pass el.checkVisibility()).
func (h *Harness) WaitForElement(ctx context.Context, selector string, visible bool, timeout time.Duration) (bool, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	selJSON, err := json.Marshal(selector)
	if err != nil {
		return false, err
	}
	var expr string
	if visible {
		expr = fmt.Sprintf(`(() => {
			const el = document.querySelector(%s);
			if (!el) return false;
			if (typeof el.checkVisibility === 'function') return el.checkVisibility();
			const r = el.getBoundingClientRect();
			return r.width > 0 && r.height > 0;
		})()`, selJSON)
	} else {
		expr = fmt.Sprintf(`Boolean(document.querySelector(%s))`, selJSON)
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		var found bool
		if err := h.EvalInto(waitCtx, expr, &found); err != nil {
			if waitCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
				return false, nil
			}
			return false, err
		}
		if found {
			return true, nil
		}
		select {
		case <-time.After(50 * time.Millisecond):
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return false, nil
		}
	}
}

// WaitForNetworkIdle waits until the active session has zero inflight Network requests
// continuously for idleDuration (returning false if timeout expires first).
func (h *Harness) WaitForNetworkIdle(ctx context.Context, idleDuration, timeout time.Duration) (bool, error) {
	if idleDuration <= 0 {
		idleDuration = 300 * time.Millisecond
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}

	sess, _, err := h.ActiveSession(ctx)
	if err != nil {
		return false, err
	}

	reqCh, cancelReq := sess.Subscribe(network.RequestWillBeSent.Method)
	defer cancelReq()
	finCh, cancelFin := sess.Subscribe(network.LoadingFinished.Method)
	defer cancelFin()
	failCh, cancelFail := sess.Subscribe(network.LoadingFailed.Method)
	defer cancelFail()

	if _, err := cdpc.Call(ctx, sess, network.Enable, network.EnableParams{}); err != nil {
		return false, fmt.Errorf("Network.enable: %w", err)
	}

	inflight := make(map[network.RequestID]struct{})
	waitCtx, cancelWait := context.WithTimeout(ctx, timeout)
	defer cancelWait()

	idleTimer := time.NewTimer(idleDuration)
	defer idleTimer.Stop()

	resetIdle := func() {
		if !idleTimer.Stop() {
			select {
			case <-idleTimer.C:
			default:
			}
		}
		if len(inflight) == 0 {
			idleTimer.Reset(idleDuration)
		}
	}

	for {
		select {
		case raw, ok := <-reqCh:
			if !ok {
				return false, cdp.ErrClosed
			}
			var ev network.EventRequestWillBeSent
			if jsonv2.Unmarshal(raw, &ev) == nil && ev.RequestID != "" {
				inflight[ev.RequestID] = struct{}{}
				if !idleTimer.Stop() {
					select {
					case <-idleTimer.C:
					default:
					}
				}
			}
		case raw, ok := <-finCh:
			if !ok {
				return false, cdp.ErrClosed
			}
			var ev network.EventLoadingFinished
			if jsonv2.Unmarshal(raw, &ev) == nil {
				delete(inflight, ev.RequestID)
				resetIdle()
			}
		case raw, ok := <-failCh:
			if !ok {
				return false, cdp.ErrClosed
			}
			var ev network.EventLoadingFailed
			if jsonv2.Unmarshal(raw, &ev) == nil {
				delete(inflight, ev.RequestID)
				resetIdle()
			}
		case <-idleTimer.C:
			if len(inflight) == 0 {
				return true, nil
			}
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return false, nil
		}
	}
}

func waitSessionLoad(ctx context.Context, sess *cdp.Session, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = defaultLoadTimeout
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for _, err := range cdpc.Events(waitCtx, sess, page.LoadEventFired) {
		return err
	}
	return waitCtx.Err()
}

const pageInfoScript = `(() => {
  const interactive = document.querySelectorAll(
    'a[href],button,input,textarea,select,[role="button"],[role="link"],[role="textbox"],[role="combobox"],[contenteditable="true"]'
  ).length;
  const text = (document.body && document.body.innerText ? document.body.innerText : '')
    .replace(/\s+/g, ' ')
    .trim()
    .slice(0, 600);
  return {
    url: location.href,
    title: document.title || '',
    viewportWidth: window.innerWidth || 0,
    viewportHeight: window.innerHeight || 0,
    scrollX: window.scrollX || 0,
    scrollY: window.scrollY || 0,
    scrollHeight: Math.max(
      document.documentElement ? document.documentElement.scrollHeight : 0,
      document.body ? document.body.scrollHeight : 0
    ),
    textPreview: text,
    interactiveCount: interactive
  };
})()`

// PageInfo returns a concise summary of the active page.
func (h *Harness) PageInfo(ctx context.Context) (*PageInfo, error) {
	_, tid, err := h.ActiveSession(ctx)
	if err != nil {
		return nil, err
	}
	var info PageInfo
	if err := h.EvalInto(ctx, pageInfoScript, &info); err != nil {
		return nil, err
	}
	info.TargetID = string(tid)
	return &info, nil
}
