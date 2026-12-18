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
		if (!el || !el.isConnected) return { found: false };
		const style = window.getComputedStyle(el);
		if (!style || style.display === 'none' || style.visibility === 'hidden' || style.pointerEvents === 'none') {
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

func executeAction(
	ctx context.Context,
	h *harness.Harness,
	snap *DOMSnapshot,
	op Operation,
	ctrl *Control,
	textRes *TextResult,
	optionIdx int,
) error {
	switch op {
	case OpClick:
		if ctrl == nil {
			return errors.New("CLICK requires a target control")
		}
		x, y, err := verifyControlFresh(ctx, h, ctrl.ID)
		if err != nil {
			return err
		}
		return h.ClickPoint(ctx, x, y)

	case OpTypeText:
		if ctrl == nil {
			return errors.New("TYPE_TEXT requires a target control")
		}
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
		return nil

	case OpSelect:
		if ctrl == nil {
			return errors.New("SELECT requires a target control")
		}
		if _, _, err := verifyControlFresh(ctx, h, ctrl.ID); err != nil {
			return err
		}
		return setSelectOption(ctx, h, ctrl.ID, optionIdx)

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

func setSelectOption(ctx context.Context, h *harness.Harness, controlID string, optionIdx int) error {
	idJSON, _ := json.Marshal(controlID)
	expr := fmt.Sprintf(`(() => {
		const el = document.querySelector('[data-jev-id="' + %s + '"]');
		if (!el || !el.options || %d < 0 || %d >= el.options.length) return false;
		el.selectedIndex = %d;
		el.value = el.options[%d].value;
		el.dispatchEvent(new Event('input', { bubbles: true }));
		el.dispatchEvent(new Event('change', { bubbles: true }));
		return true;
	})()`, idJSON, optionIdx, optionIdx, optionIdx, optionIdx)
	var ok bool
	if err := h.EvalInto(ctx, expr, &ok); err != nil {
		return err
	}
	if !ok {
		return ErrStaleElement
	}
	return nil
}
