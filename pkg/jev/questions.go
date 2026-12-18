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

// BuildDecisionRequest constructs a single-round-trip System One request with parallel
// operation and dynamic target-index choice questions.
func BuildDecisionRequest(model, task string, snap *DOMSnapshot, history []HistoryEntry) SystemOneRequest {
	hasControls := snap != nil && len(snap.Controls) > 0

	opCriteria := map[string]string{
		string(OpScrollUp):   "Scroll up the viewport to see earlier content.",
		string(OpScrollDown): "Scroll down the viewport to reveal more controls or results.",
		string(OpWait):       "Wait briefly for asynchronous loading or navigation to finish.",
		string(OpDone):       "The task goal is already satisfied on the current page.",
		string(OpBlocked):    "Task cannot proceed (missing login, CAPTCHA, impossible state, or stuck loop).",
	}
	if hasControls {
		opCriteria[string(OpClick)] = "Click a visible link, button, tab, checkbox, or menu item."
		opCriteria[string(OpTypeText)] = "Type text into a visible text input, search box, or textarea."
		opCriteria[string(OpSelect)] = "Select an option from a visible <select> dropdown."
	}

	questions := map[string]Question{
		"operation": {
			Type:         QuestionChoice,
			Instructions: "Choose the single best next browser operation to complete the user task.",
			Criteria:     opCriteria,
		},
	}

	if hasControls {
		targetCriteria := make(map[string]string, len(snap.Controls))
		for _, c := range snap.Controls {
			targetCriteria[strconv.Itoa(c.Index)] = fmt.Sprintf("[%d] %s", c.Index, FormatControlSummary(c))
		}
		questions["target"] = Question{
			Type:         QuestionChoice,
			Instructions: "If the operation targets an element (CLICK, TYPE_TEXT, or SELECT), choose the exact index of that control.",
			Criteria:     targetCriteria,
		}
	}

	state := map[string]any{
		"task":             task,
		"url":              safeString(snap, func(s *DOMSnapshot) string { return s.URL }),
		"title":            safeString(snap, func(s *DOMSnapshot) string { return s.Title }),
		"controls_table":   FormatControlTable(snap),
		"page_text":        safeString(snap, func(s *DOMSnapshot) string { return s.PageTextSnippet }),
		"recent_history":   tailHistory(history, 8),
		"scroll_y":         safeFloat(snap, func(s *DOMSnapshot) float64 { return s.ScrollY }),
		"scroll_height":    safeFloat(snap, func(s *DOMSnapshot) float64 { return s.ScrollHeight }),
		"viewport_height":  safeFloat(snap, func(s *DOMSnapshot) float64 { return s.ViewportHeight }),
	}

	return SystemOneRequest{
		Model:     model,
		State:     state,
		Questions: questions,
	}
}

// BuildSelectOptionRequest constructs a System One choice question over a <select>'s options.
func BuildSelectOptionRequest(model, task string, ctrl Control, snap *DOMSnapshot) SystemOneRequest {
	criteria := make(map[string]string, len(ctrl.Options))
	for i, opt := range ctrl.Options {
		label := opt.Text
		if label == "" {
			label = opt.Value
		}
		criteria[strconv.Itoa(i)] = fmt.Sprintf("value=%q label=%q selected=%v", opt.Value, label, opt.Selected)
	}
	return SystemOneRequest{
		Model: model,
		State: map[string]any{
			"task":    task,
			"url":     safeString(snap, func(s *DOMSnapshot) string { return s.URL }),
			"control": FormatControlSummary(ctrl),
		},
		Questions: map[string]Question{
			"option": {
				Type:         QuestionChoice,
				Instructions: "Choose the option index to select in this dropdown for the user task.",
				Criteria:     criteria,
			},
		},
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
