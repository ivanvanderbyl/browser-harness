package harness

import (
	"context"
	"fmt"

	cdpc "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/target"
)

// TabInfo describes an open browser page target.
type TabInfo struct {
	TargetID string `json:"targetId"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	Active   bool   `json:"active"`
}

// ListTabs returns all open page targets and marks the active target.
func (h *Harness) ListTabs(ctx context.Context) ([]TabInfo, error) {
	res, err := cdpc.Call(ctx, h.client, target.GetTargets, target.GetTargetsParams{})
	if err != nil {
		return nil, fmt.Errorf("Target.getTargets: %w", err)
	}
	active := string(h.ActiveTargetID())
	var tabs []TabInfo
	for _, info := range res.TargetInfos {
		if info == nil || info.Type != "page" {
			continue
		}
		tabs = append(tabs, TabInfo{
			TargetID: string(info.TargetID),
			Title:    info.Title,
			URL:      info.URL,
			Active:   string(info.TargetID) == active,
		})
	}
	return tabs, nil
}

// NewTab opens a new tab at url (defaults to about:blank) and switches the active target to it.
func (h *Harness) NewTab(ctx context.Context, url string) (TabInfo, error) {
	if url == "" {
		url = "about:blank"
	}
	res, err := cdpc.Call(ctx, h.client, target.CreateTarget, target.CreateTargetParams{
		URL: url,
	})
	if err != nil {
		return TabInfo{}, fmt.Errorf("Target.createTarget: %w", err)
	}
	if _, err := h.sessionForTarget(ctx, res.TargetID); err != nil {
		return TabInfo{}, err
	}
	h.mu.Lock()
	h.activeTargetID = res.TargetID
	h.mu.Unlock()

	tabs, err := h.ListTabs(ctx)
	if err == nil {
		for _, t := range tabs {
			if t.TargetID == string(res.TargetID) {
				return t, nil
			}
		}
	}
	return TabInfo{TargetID: string(res.TargetID), URL: url, Active: true}, nil
}

// SwitchTab selects and activates the target tab.
func (h *Harness) SwitchTab(ctx context.Context, targetID string) (TabInfo, error) {
	tid := target.ID(targetID)
	if _, err := h.sessionForTarget(ctx, tid); err != nil {
		return TabInfo{}, err
	}
	if _, err := cdpc.Call(ctx, h.client, target.ActivateTarget, target.ActivateTargetParams{
		TargetID: tid,
	}); err != nil {
		return TabInfo{}, fmt.Errorf("Target.activateTarget: %w", err)
	}
	h.mu.Lock()
	h.activeTargetID = tid
	h.mu.Unlock()

	tabs, err := h.ListTabs(ctx)
	if err == nil {
		for _, t := range tabs {
			if t.TargetID == targetID {
				return t, nil
			}
		}
	}
	return TabInfo{TargetID: targetID, Active: true}, nil
}

// CloseTab closes the specified target (or the active target if targetID is empty).
func (h *Harness) CloseTab(ctx context.Context, targetID string) error {
	tid := target.ID(targetID)
	if tid == "" {
		tid = h.ActiveTargetID()
		if tid == "" {
			_, activeID, err := h.ActiveSession(ctx)
			if err != nil {
				return err
			}
			tid = activeID
		}
	}
	if _, err := cdpc.Call(ctx, h.client, target.CloseTarget, target.CloseTargetParams{
		TargetID: tid,
	}); err != nil {
		return fmt.Errorf("Target.closeTarget: %w", err)
	}
	h.forgetTarget(tid)
	return nil
}
