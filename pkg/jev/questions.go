package jev

import (
	"fmt"
	"strconv"
	"strings"
)

// Operation enumerates Jev's constrained browser action vocabulary.
type Operation string

const (
	OpClick      Operation = "CLICK"
	OpTypeText   Operation = "TYPE_TEXT"
	OpSelect     Operation = "SELECT"
	OpScrollUp   Operation = "SCROLL_UP"
	OpScrollDown Operation = "SCROLL_DOWN"
	OpWait       Operation = "WAIT"
	OpDone       Operation = "DONE"
	OpBlocked    Operation = "BLOCKED"
)

// HistoryEntry records a single previous step in the agent loop.
type HistoryEntry struct {
	Step        int       `json:"step"`
	URL         string    `json:"url"`
	Operation   Operation `json:"operation"`
	TargetIndex int       `json:"targetIndex,omitempty"`
	TargetLabel string    `json:"targetLabel,omitempty"`
	TypedText   string    `json:"typedText,omitempty"`
	Note        string    `json:"note,omitempty"`
}

// TargetBinding maps a choice key in an operation-specific head back to a Control and optional select option.
type TargetBinding struct {
	Key         string
	Control     Control
	OptionIndex int
	OptionValue string
	OptionLabel string
}

// ActionSpace encapsulates operation-specific target heads for one DOMSnapshot.
type ActionSpace struct {
	Operations map[string]string
	Targets    map[Operation]map[string]TargetBinding
}

// BuildActionSpace groups visible, unoccluded controls into operation-specific choice heads.
func BuildActionSpace(snap *DOMSnapshot) ActionSpace {
	ops := map[string]string{
		string(OpScrollUp):   "Scroll up the viewport to see earlier content.",
		string(OpScrollDown): "Scroll down the viewport to reveal more controls or results.",
		string(OpWait):       "Wait briefly for asynchronous loading or navigation to finish.",
		string(OpDone):       "Every requirement of the task is visibly satisfied on the current page.",
		string(OpBlocked):    "No supported operation can make progress (missing login, CAPTCHA, or impossible state).",
	}
	targets := make(map[Operation]map[string]TargetBinding)

	if snap == nil {
		return ActionSpace{Operations: ops, Targets: targets}
	}

	for _, c := range snap.Controls {
		if c.Occluded {
			continue
		}
		idxStr := strconv.Itoa(c.Index)
		if c.SupportsOperation(OpClick) {
			ops[string(OpClick)] = "Click a visible link, button, checkbox, radio, tab, or menu option."
			if targets[OpClick] == nil {
				targets[OpClick] = make(map[string]TargetBinding)
			}
			targets[OpClick][idxStr] = TargetBinding{
				Key:     idxStr,
				Control: c,
			}
		}
		if c.SupportsOperation(OpTypeText) {
			ops[string(OpTypeText)] = "Enter or replace text in an editable field. A small text model supplies the value."
			if targets[OpTypeText] == nil {
				targets[OpTypeText] = make(map[string]TargetBinding)
			}
			targets[OpTypeText][idxStr] = TargetBinding{
				Key:     idxStr,
				Control: c,
			}
		}
		if c.SupportsOperation(OpSelect) {
			opts := c.SelectableOptions()
			if len(opts) > 0 {
				ops[string(OpSelect)] = "Select an observed dropdown value."
				if targets[OpSelect] == nil {
					targets[OpSelect] = make(map[string]TargetBinding)
				}
				for i, opt := range opts {
					key := fmt.Sprintf("%d:%d", c.Index, i+1)
					lbl := opt.Text
					if lbl == "" {
						lbl = opt.Value
					}
					targets[OpSelect][key] = TargetBinding{
						Key:         key,
						Control:     c,
						OptionIndex: i,
						OptionValue: opt.Value,
						OptionLabel: lbl,
					}
				}
			}
		}
	}

	return ActionSpace{Operations: ops, Targets: targets}
}

// TargetHeadName returns the System One question name for an operation requiring a target.
func TargetHeadName(op Operation) string {
	switch op {
	case OpClick:
		return "click_target"
	case OpTypeText:
		return "type_text_target"
	case OpSelect:
		return "select_target"
	default:
		return ""
	}
}

// BuildDecisionRequest constructs a single-round-trip System One request with
// operation and operation-specific target choice heads.
func BuildDecisionRequest(model, task string, snap *DOMSnapshot, history []HistoryEntry) SystemOneRequest {
	space := BuildActionSpace(snap)
	return buildDecisionRequestFromSpace(model, task, snap, history, space)
}

func buildDecisionRequestFromSpace(model, task string, snap *DOMSnapshot, history []HistoryEntry, space ActionSpace) SystemOneRequest {
	questions := map[string]Question{
		"operation": {
			Type:         QuestionChoice,
			Instructions: fmt.Sprintf("Task: %s. Choose the single best next browser operation.", task),
			Criteria:     space.Operations,
		},
	}

	for _, op := range []Operation{OpClick, OpTypeText, OpSelect} {
		bindings := space.Targets[op]
		if len(bindings) == 0 {
			continue
		}
		criteria := make(map[string]string, len(bindings))
		for key, b := range bindings {
			if op == OpSelect {
				criteria[key] = fmt.Sprintf("[%s] %s -> option %q (value=%q)", key, FormatControlSummary(b.Control), b.OptionLabel, b.OptionValue)
			} else {
				criteria[key] = fmt.Sprintf("[%s] %s", key, FormatControlSummary(b.Control))
			}
		}
		questions[TargetHeadName(op)] = Question{
			Type:         QuestionChoice,
			Instructions: fmt.Sprintf("Task: %s. If operation is %s, choose the exact target key.", task, op),
			Criteria:     criteria,
		}
	}

	state := map[string]any{
		"task":            task,
		"url":             safeString(snap, func(s *DOMSnapshot) string { return s.URL }),
		"title":           safeString(snap, func(s *DOMSnapshot) string { return s.Title }),
		"controls_table":  FormatControlTable(snap),
		"page_text":       safeString(snap, func(s *DOMSnapshot) string { return s.PageTextSnippet }),
		"recent_history":  tailHistory(history, 10),
		"scroll_y":        safeFloat(snap, func(s *DOMSnapshot) float64 { return s.ScrollY }),
		"scroll_height":   safeFloat(snap, func(s *DOMSnapshot) float64 { return s.ScrollHeight }),
		"viewport_height": safeFloat(snap, func(s *DOMSnapshot) float64 { return s.ViewportHeight }),
	}

	return SystemOneRequest{
		Model:     model,
		State:     state,
		Questions: questions,
	}
}

func (op Operation) RequiresTarget() bool {
	return op == OpClick || op == OpTypeText || op == OpSelect
}

func ParseOperation(s string) Operation {
	switch Operation(strings.ToUpper(strings.TrimSpace(s))) {
	case OpClick:
		return OpClick
	case OpTypeText:
		return OpTypeText
	case OpSelect:
		return OpSelect
	case OpScrollUp:
		return OpScrollUp
	case OpScrollDown:
		return OpScrollDown
	case OpWait:
		return OpWait
	case OpDone:
		return OpDone
	case OpBlocked:
		return OpBlocked
	default:
		return OpBlocked
	}
}

func tailHistory(history []HistoryEntry, maxEntries int) []HistoryEntry {
	if len(history) <= maxEntries {
		return history
	}
	return history[len(history)-maxEntries:]
}

func safeString(snap *DOMSnapshot, fn func(*DOMSnapshot) string) string {
	if snap == nil {
		return ""
	}
	return fn(snap)
}

func safeFloat(snap *DOMSnapshot, fn func(*DOMSnapshot) float64) float64 {
	if snap == nil {
		return 0
	}
	return fn(snap)
}
