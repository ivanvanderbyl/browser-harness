package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	cdpc "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"

	"github.com/ivanvanderbyl/browser-harness/pkg/cdp"
)

// Harness wraps a CDP Client with active-tab tracking and concise browser primitives.
type Harness struct {
	client *cdp.Client

	mu             sync.Mutex
	activeTargetID target.ID
	sessions       map[target.ID]*cdp.Session
	pageEnabled    map[string]bool
}

// New constructs a Harness over an active CDP Client.
func New(client *cdp.Client) *Harness {
	return &Harness{
		client:      client,
		sessions:    make(map[target.ID]*cdp.Session),
		pageEnabled: make(map[string]bool),
	}
}

// Client returns the underlying CDP client.
func (h *Harness) Client() *cdp.Client {
	return h.client
}

// ActiveSession returns the currently active page session, auto-attaching to a page target if needed.
func (h *Harness) ActiveSession(ctx context.Context) (*cdp.Session, target.ID, error) {
	h.mu.Lock()
	tid := h.activeTargetID
	sess := h.sessions[tid]
	h.mu.Unlock()

	if tid != "" && sess != nil {
		return sess, tid, nil
	}

	targetsRes, err := cdpc.Call(ctx, h.client, target.GetTargets, target.GetTargetsParams{})
	if err != nil {
		return nil, "", fmt.Errorf("list targets: %w", err)
	}

	chosen, sess, ok, err := h.pickVisiblePageTarget(ctx, targetsRes.TargetInfos)
	if err != nil {
		return nil, "", err
	}
	if !ok {
		return nil, "", errors.New("no open page targets found; open a tab or call NewTab")
	}
	if sess == nil {
		sess, err = h.sessionForTarget(ctx, chosen.TargetID)
		if err != nil {
			return nil, "", err
		}
	}
	h.mu.Lock()
	if h.activeTargetID == "" {
		h.activeTargetID = chosen.TargetID
	}
	tid = h.activeTargetID
	sess = h.sessions[tid]
	h.mu.Unlock()
	return sess, tid, nil
}

// ActiveTargetID returns the currently selected target ID, if any.
func (h *Harness) ActiveTargetID() target.ID {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.activeTargetID
}

// CDP executes a raw CDP method.
// If targetID is "browser", the command runs at browser scope (empty sessionId).
// If targetID is empty, it runs on the active tab session (falling back to browser scope for Target.*).
func (h *Harness) CDP(ctx context.Context, targetID, method string, params any) (json.RawMessage, error) {
	if targetID == "browser" {
		return h.client.SendRaw(ctx, "", method, params)
	}
	if targetID != "" {
		sess, err := h.sessionForTarget(ctx, target.ID(targetID))
		if err != nil {
			return nil, err
		}
		return sess.SendRaw(ctx, method, params)
	}
	if strings.HasPrefix(method, "Target.") || strings.HasPrefix(method, "Browser.") {
		return h.client.SendRaw(ctx, "", method, params)
	}
	sess, _, err := h.ActiveSession(ctx)
	if err != nil {
		return nil, err
	}
	return sess.SendRaw(ctx, method, params)
}

func (h *Harness) sessionForTarget(ctx context.Context, tid target.ID) (*cdp.Session, error) {
	h.mu.Lock()
	if sess := h.sessions[tid]; sess != nil {
		h.mu.Unlock()
		return sess, nil
	}
	h.mu.Unlock()

	sess, err := h.client.AttachTarget(ctx, tid)
	if err != nil {
		return nil, fmt.Errorf("attach target %s: %w", tid, err)
	}

	h.mu.Lock()
	if existing := h.sessions[tid]; existing != nil {
		h.mu.Unlock()
		return existing, nil
	}
	h.sessions[tid] = sess
	h.mu.Unlock()
	return sess, nil
}

func (h *Harness) ensurePageEnabled(ctx context.Context, sess *cdp.Session) error {
	h.mu.Lock()
	enabled := h.pageEnabled[sess.ID()]
	h.mu.Unlock()
	if enabled {
		return nil
	}
	if _, err := cdpc.Call(ctx, sess, page.Enable, page.EnableParams{}); err != nil {
		return fmt.Errorf("Page.enable: %w", err)
	}
	h.mu.Lock()
	h.pageEnabled[sess.ID()] = true
	h.mu.Unlock()
	return nil
}

func (h *Harness) forgetTarget(tid target.ID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if sess := h.sessions[tid]; sess != nil {
		delete(h.pageEnabled, sess.ID())
	}
	delete(h.sessions, tid)
	if h.activeTargetID == tid {
		h.activeTargetID = ""
	}
}

func (h *Harness) pickVisiblePageTarget(ctx context.Context, infos []*target.Info) (*target.Info, *cdp.Session, bool, error) {
	var normalPages []*target.Info
	var fallback *target.Info
	for _, info := range infos {
		if info == nil || info.Type != "page" {
			continue
		}
		if fallback == nil {
			fallback = info
		}
		if !isInternalURL(info.URL) {
			normalPages = append(normalPages, info)
		}
	}
	if len(normalPages) == 0 {
		if fallback != nil {
			return fallback, nil, true, nil
		}
		return nil, nil, false, nil
	}
	if len(normalPages) == 1 {
		return normalPages[0], nil, true, nil
	}

	// Probe multiple normal pages to prefer the foreground visible tab the user is viewing.
	for _, info := range normalPages {
		probeCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		sess, err := h.client.AttachTarget(probeCtx, info.TargetID)
		if err != nil {
			cancel()
			continue
		}
		returnByValue := true
		res, evalErr := cdpc.Call(probeCtx, sess, runtime.Evaluate, runtime.EvaluateParams{
			Expression:    `document.visibilityState === 'visible'`,
			ReturnByValue: &returnByValue,
		})
		cancel()

		visible := false
		if evalErr == nil && res.ExceptionDetails == nil && res.Result != nil && len(res.Result.Value) > 0 {
			_ = json.Unmarshal(res.Result.Value, &visible)
		}
		if visible {
			h.mu.Lock()
			if existing := h.sessions[info.TargetID]; existing != nil {
				_ = h.client.DetachTarget(ctx, sess.ID())
				sess = existing
			} else {
				h.sessions[info.TargetID] = sess
			}
			h.mu.Unlock()
			return info, sess, true, nil
		}
		_ = h.client.DetachTarget(ctx, sess.ID())
	}

	return normalPages[0], nil, true, nil
}

func isInternalURL(u string) bool {
	return strings.HasPrefix(u, "devtools://") ||
		strings.HasPrefix(u, "chrome-extension://") ||
		strings.HasPrefix(u, "chrome://")
}
