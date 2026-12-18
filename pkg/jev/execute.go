package jev

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ivanvanderbyl/browser-harness/pkg/harness"
)

// ErrStaleElement indicates the target control mutated, moved off-screen, or became occluded before execution.
var ErrStaleElement = errors.New("jev: target element is stale or occluded")

// DropdownExecutionError indicates a <select> mutation failed or its execution context was interrupted
// after change events may already have fired, so it must not be blindly retried as stale.
type DropdownExecutionError struct {
	Cause error
}

func (e *DropdownExecutionError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("Dropdown execution failed: %v", e.Cause)
	}
	return "Dropdown execution failed"
}

func (e *DropdownExecutionError) Unwrap() error {
	return e.Cause
}

// CheckFresh verifies whether snap is still semantically fresh.
// If ctrl is non-nil (action-specific guard), it checks that ctrl's DOM node identity still exists
// and its enclosing scope fingerprint has not changed (allowing unrelated visible text outside the form).
// If ctrl is nil (terminal / whole-page guard), it checks the whole-page semantic fingerprint.
func CheckFresh(ctx context.Context, h *harness.Harness, snap *DOMSnapshot, ctrl *Control) (bool, error) {
	if snap == nil {
		return false, nil
	}
	current, err := SnapshotDOM(ctx, h)
	if err != nil {
		return false, err
	}
	if current.URL != snap.URL {
		return false, nil
	}
	if ctrl == nil {
		return current.Fingerprint == snap.Fingerprint, nil
	}

	var matched *Control
	for i := range current.Controls {
		if current.Controls[i].NodeID == ctrl.NodeID {
			matched = &current.Controls[i]
			break
		}
	}
	if matched == nil {
		return false, nil
	}
	if matched.ReadOnly != ctrl.ReadOnly || matched.Label != ctrl.Label {
		return false, nil
	}

	prevScope := snap.ScopeFingerprints[ctrl.ScopeKey]
	curScope := current.ScopeFingerprints[matched.ScopeKey]
	if prevScope == "" || curScope == "" || prevScope != curScope {
		return false, nil
	}
	return true, nil
}

type freshTarget struct {
	Found    bool    `json:"found"`
	Occluded bool    `json:"occluded"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
}

func verifyControlFresh(ctx context.Context, h *harness.Harness, controlID string) (float64, float64, error) {
	idJSON, _ := json.Marshal(controlID)
	expr := fmt.Sprintf(`(() => {
		const targetId = %s;
		function findByJevId(root) {
			const direct = root.querySelector('[data-jev-id="' + targetId + '"]');
			if (direct) return direct;
			const all = root.querySelectorAll('*');
			for (let i = 0; i < all.length; i++) {
				if (all[i].shadowRoot) {
					const found = findByJevId(all[i].shadowRoot);
					if (found) return found;
				}
			}
			return null;
		}
		const el = findByJevId(document);
		if (!el || !el.isConnected || el.disabled || el.getAttribute('aria-disabled') === 'true') return { found: false };
		const style = window.getComputedStyle(el);
		if (!style || style.display === 'none' || style.visibility === 'hidden' || parseFloat(style.opacity || '1') <= 0.01 || style.pointerEvents === 'none') {
			return { found: false };
		}
		el.scrollIntoView({ block: 'nearest', inline: 'nearest', behavior: 'instant' });
		const r = el.getBoundingClientRect();
		if (r.width < 2 || r.height < 2) return { found: false };
		const iw = window.innerWidth || document.documentElement.clientWidth || 0;
		const ih = window.innerHeight || document.documentElement.clientHeight || 0;
		const cx = Math.min(Math.max(r.left + r.width / 2, 1), iw - 1);
		const cy = Math.min(Math.max(r.top + r.height / 2, 1), ih - 1);

		let hit = document.elementFromPoint(cx, cy);
		while (hit && hit.shadowRoot) {
			const inner = hit.shadowRoot.elementFromPoint(cx, cy);
			if (!inner || inner === hit) break;
			hit = inner;
		}
		let occluded = true;
		if (hit && (hit === el || el.contains(hit) || hit.contains(el))) {
			occluded = false;
		} else if (hit && el.id) {
			const lbl = hit.closest('label');
			if (lbl && lbl.htmlFor === el.id) occluded = false;
		}
		return { found: true, occluded: occluded, x: cx, y: cy };
	})()`, idJSON)

	var res freshTarget
	if err := h.EvalInto(ctx, expr, &res); err != nil {
		return 0, 0, err
	}
	if !res.Found || res.Occluded {
		return 0, 0, ErrStaleElement
	}
	return res.X, res.Y, nil
}

// ExecuteBinding dispatches a single guarded browser action directly against snap.
func ExecuteBinding(
	ctx context.Context,
	h *harness.Harness,
	snap *DOMSnapshot,
	op Operation,
	binding *TargetBinding,
	textRes *TextResult,
) error {
	var ctrl *Control
	if binding != nil {
		ctrl = &binding.Control
	}
	if op.RequiresTarget() {
		if ctrl == nil {
			return fmt.Errorf("%s requires a target control", op)
		}
		if !ctrl.SupportsOperation(op) {
			return fmt.Errorf("control %q does not support operation %s", ctrl.Label, op)
		}
		fresh, err := CheckFresh(ctx, h, snap, ctrl)
		if err != nil {
			return err
		}
		if !fresh {
			return ErrStaleElement
		}
	}

	switch op {
	case OpClick:
		x, y, err := verifyControlFresh(ctx, h, ctrl.ID)
		if err != nil {
			return err
		}
		return h.ClickPoint(ctx, x, y)

	case OpTypeText:
		if textRes == nil {
			return errors.New("TYPE_TEXT requires generated text")
		}
		x, y, err := verifyControlFresh(ctx, h, ctrl.ID)
		if err != nil {
			return err
		}
		if err := h.ClickPoint(ctx, x, y); err != nil {
			return err
		}
		if err := clearControlValue(ctx, h, ctrl.ID); err != nil {
			return err
		}
		if textRes.Text != "" {
			if err := h.Type(ctx, textRes.Text); err != nil {
				return err
			}
		}
		if textRes.PressEnter {
			if err := h.PressKey(ctx, "Enter"); err != nil {
				return err
			}
		}
		if ctrl.Role == "combobox" && ctrl.AriaControls != "" {
			waitForComboboxOptions(ctx, h, ctrl.AriaControls)
		}
		return nil

	case OpSelect:
		if _, _, err := verifyControlFresh(ctx, h, ctrl.ID); err != nil {
			return err
		}
		return SetSelectOptionByValue(ctx, h, ctrl.ID, binding.OptionValue)

	case OpScrollUp, OpScrollDown:
		vh := 600.0
		if snap != nil && snap.ViewportHeight > 0 {
			vh = snap.ViewportHeight
		}
		delta := vh * 0.75
		if op == OpScrollUp {
			delta = -delta
		}
		return h.Scroll(ctx, 0, delta)

	case OpWait:
		select {
		case <-time.After(750 * time.Millisecond):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}

	default:
		return fmt.Errorf("non-executable operation %q", op)
	}
}

func waitForComboboxOptions(ctx context.Context, h *harness.Harness, listboxID string) {
	idJSON, _ := json.Marshal(listboxID)
	expr := fmt.Sprintf(`(() => {
		const box = document.getElementById(%s);
		if (!box) return false;
		return box.querySelectorAll('[role="option"],option,li').length > 0;
	})()`, idJSON)

	deadline := time.Now().Add(350 * time.Millisecond)
	for time.Now().Before(deadline) {
		var ready bool
		if err := h.EvalInto(ctx, expr, &ready); err == nil && ready {
			return
		}
		select {
		case <-time.After(40 * time.Millisecond):
		case <-ctx.Done():
			return
		}
	}
}

func clearControlValue(ctx context.Context, h *harness.Harness, controlID string) error {
	idJSON, _ := json.Marshal(controlID)
	expr := fmt.Sprintf(`(() => {
		const targetId = %s;
		function findByJevId(root) {
			const direct = root.querySelector('[data-jev-id="' + targetId + '"]');
			if (direct) return direct;
			const all = root.querySelectorAll('*');
			for (let i = 0; i < all.length; i++) {
				if (all[i].shadowRoot) {
					const found = findByJevId(all[i].shadowRoot);
					if (found) return found;
				}
			}
			return null;
		}
		const el = findByJevId(document);
		if (!el) return false;
		el.focus();
		if ('value' in el && el.value) {
			el.value = '';
			el.dispatchEvent(new Event('input', { bubbles: true }));
		} else if (el.isContentEditable && el.textContent) {
			el.textContent = '';
			el.dispatchEvent(new Event('input', { bubbles: true }));
		}
		return true;
	})()`, idJSON)
	var ok bool
	if err := h.EvalInto(ctx, expr, &ok); err != nil {
		return err
	}
	if !ok {
		return ErrStaleElement
	}
	return nil
}

// SetSelectOptionByValue selects optionValue on the <select> matching controlID.
// If evaluation fails or returns an incomplete result (e.g. page navigated mid-eval),
// it returns *DropdownExecutionError rather than ErrStaleElement.
func SetSelectOptionByValue(ctx context.Context, h *harness.Harness, controlID, optionValue string) error {
	idJSON, _ := json.Marshal(controlID)
	valJSON, _ := json.Marshal(optionValue)
	expr := fmt.Sprintf(`(() => {
		const targetId = %s;
		const wanted = %s;
		const el = document.querySelector('[data-jev-id="' + targetId + '"]');
		if (!el || !el.options) return false;
		let idx = -1;
		for (let i = 0; i < el.options.length; i++) {
			if (!el.options[i].disabled && (el.options[i].value === wanted || el.options[i].text.trim() === wanted)) {
				idx = i;
				break;
			}
		}
		if (idx < 0) return false;
		el.selectedIndex = idx;
		el.value = el.options[idx].value;
		el.dispatchEvent(new Event('input', { bubbles: true }));
		el.dispatchEvent(new Event('change', { bubbles: true }));
		return true;
	})()`, idJSON, valJSON)

	raw, err := h.Eval(ctx, expr)
	if err != nil {
		return &DropdownExecutionError{Cause: err}
	}
	var ok bool
	if err := json.Unmarshal(raw, &ok); err != nil || !ok {
		return &DropdownExecutionError{Cause: fmt.Errorf("unexpected dropdown result %s", string(raw))}
	}
	return nil
}
