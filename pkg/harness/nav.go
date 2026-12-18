package harness

import (
	"context"
	"fmt"
	"time"

	cdpc "github.com/chromedp/cdproto/cdp"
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
				// SPAs or long-polling pages may time out waiting for loadEventFired; return current info if context wasn't canceled by caller.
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
