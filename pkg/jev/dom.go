package jev

import (
	"context"
	_ "embed"
	"fmt"
	"hash/fnv"
	"slices"
	"sort"
	"strings"

	"github.com/ivanvanderbyl/browser-harness/pkg/harness"
)

//go:embed snapshot.js
var snapshotScript string

// SelectOption represents an enabled option inside a <select> control.
type SelectOption struct {
	Value    string `json:"value"`
	Text     string `json:"text"`
	Selected bool   `json:"selected"`
}

// Control represents a single visible interactive element from the DOM snapshot.
type Control struct {
	Index        int            `json:"index"`
	NodeID       int            `json:"nodeId"`
	ID           string         `json:"id"`
	Tag          string         `json:"tag"`
	Type         string         `json:"type,omitempty"`
	Role         string         `json:"role,omitempty"`
	Label        string         `json:"label,omitempty"`
	Placeholder  string         `json:"placeholder,omitempty"`
	Value        string         `json:"value,omitempty"`
	Href         string         `json:"href,omitempty"`
	Checked      bool           `json:"checked,omitempty"`
	ReadOnly     bool           `json:"readOnly,omitempty"`
	Selected     bool           `json:"selected,omitempty"`
	Expanded     string         `json:"expanded,omitempty"`
	AriaControls string         `json:"ariaControls,omitempty"`
	Operations   []Operation    `json:"operations,omitempty"`
	Occluded     bool           `json:"occluded,omitempty"`
	ScopeKey     string         `json:"scopeKey,omitempty"`
	X            float64        `json:"x"`
	Y            float64        `json:"y"`
	Width        float64        `json:"width"`
	Height       float64        `json:"height"`
	Options      []SelectOption `json:"options,omitempty"`
}

// SupportsOperation reports whether op is allowed on this control.
func (c Control) SupportsOperation(op Operation) bool {
	return slices.Contains(c.Operations, op)
}

// SelectableOptions returns enabled non-selected options (falling back to all enabled options if none differ).
func (c Control) SelectableOptions() []SelectOption {
	if len(c.Options) == 0 {
		return nil
	}
	var unselected []SelectOption
	for _, o := range c.Options {
		if !o.Selected {
			unselected = append(unselected, o)
		}
	}
	if len(unselected) > 0 {
		return unselected
	}
	return c.Options
}

// DOMSnapshot captures the current page state and indexed interactive controls without screenshots.
type DOMSnapshot struct {
	URL               string            `json:"url"`
	Title             string            `json:"title"`
	ViewportWidth     float64           `json:"viewportWidth"`
	ViewportHeight    float64           `json:"viewportHeight"`
	ScrollX           float64           `json:"scrollX"`
	ScrollY           float64           `json:"scrollY"`
	ScrollHeight      float64           `json:"scrollHeight"`
	PageTextSnippet   string            `json:"pageTextSnippet"`
	VisibleText       string            `json:"visibleText"`
	ScopeTexts        map[string]string `json:"scopeTexts,omitempty"`
	Controls          []Control         `json:"controls"`
	Fingerprint       string            `json:"fingerprint"`
	ScopeFingerprints map[string]string `json:"scopeFingerprints,omitempty"`
}

// SnapshotDOM executes a single atomic DOM read via Harness.EvalInto and computes semantic fingerprints.
func SnapshotDOM(ctx context.Context, h *harness.Harness) (*DOMSnapshot, error) {
	var snap DOMSnapshot
	if err := h.EvalInto(ctx, snapshotScript, &snap); err != nil {
		return nil, fmt.Errorf("snapshot DOM: %w", err)
	}
	FinalizeSnapshot(&snap)
	return &snap, nil
}

// FinalizeSnapshot computes deterministic semantic fingerprints for snap (ignoring screenshots).
func FinalizeSnapshot(snap *DOMSnapshot) {
	if snap == nil {
		return
	}
	for i := range snap.Controls {
		if snap.Controls[i].Index == 0 {
			snap.Controls[i].Index = i + 1
		}
		if len(snap.Controls[i].Operations) == 0 {
			snap.Controls[i].Operations = inferOperations(snap.Controls[i])
		}
	}
	snap.Fingerprint = computeFingerprint(snap)
	snap.ScopeFingerprints = computeScopeFingerprints(snap)
}

func inferOperations(c Control) []Operation {
	if c.Tag == "select" {
		return []Operation{OpSelect}
	}
	if c.ReadOnly {
		return []Operation{OpClick}
	}
	if c.Tag == "input" {
		switch c.Type {
		case "checkbox", "radio", "button", "submit", "reset", "image", "file":
			return []Operation{OpClick}
		default:
			return []Operation{OpTypeText, OpClick}
		}
	}
	if c.Tag == "textarea" || c.Role == "textbox" || c.Role == "searchbox" || c.Role == "combobox" {
		return []Operation{OpTypeText, OpClick}
	}
	return []Operation{OpClick}
}

// FormatControlTable renders a compact, numbered table of unoccluded controls for Jev and TextGenerator.
func FormatControlTable(snap *DOMSnapshot) string {
	if snap == nil || len(snap.Controls) == 0 {
		return "(no visible interactive controls)"
	}
	var b strings.Builder
	for _, c := range snap.Controls {
		if c.Occluded {
			continue
		}
		fmt.Fprintf(&b, "[%d] %s\n", c.Index, FormatControlSummary(c))
	}
	out := strings.TrimRight(b.String(), "\n")
	if out == "" {
		return "(no visible interactive controls)"
	}
	return out
}

// FormatControlSummary returns a concise single-line description of a control.
func FormatControlSummary(c Control) string {
	var b strings.Builder
	b.WriteByte('<')
	b.WriteString(c.Tag)
	if c.Type != "" {
		fmt.Fprintf(&b, " type=%q", c.Type)
	}
	if c.Role != "" && c.Role != c.Tag {
		fmt.Fprintf(&b, " role=%q", c.Role)
	}
	b.WriteByte('>')

	if c.Label != "" {
		fmt.Fprintf(&b, " %q", c.Label)
	}
	if c.Placeholder != "" && c.Placeholder != c.Label {
		fmt.Fprintf(&b, " placeholder=%q", c.Placeholder)
	}
	if c.Value != "" && c.Type != "password" {
		fmt.Fprintf(&b, " value=%q", c.Value)
	}
	if c.Checked {
		b.WriteString(" checked")
	}
	if c.ReadOnly {
		b.WriteString(" readonly")
	}
	if c.Selected {
		b.WriteString(" selected")
	}
	if c.Expanded != "" {
		fmt.Fprintf(&b, " expanded=%s", c.Expanded)
	}
	if len(c.Options) > 0 {
		var optLabels []string
		for i, o := range c.Options {
			if i >= 8 {
				optLabels = append(optLabels, "...")
				break
			}
			lbl := o.Text
			if lbl == "" {
				lbl = o.Value
			}
			optLabels = append(optLabels, lbl)
		}
		fmt.Fprintf(&b, " options=[%s]", strings.Join(optLabels, ", "))
	}
	return b.String()
}

func computeFingerprint(snap *DOMSnapshot) string {
	h := fnv.New64a()
	vis := snap.VisibleText
	if vis == "" {
		vis = snap.PageTextSnippet
	}
	_, _ = fmt.Fprintf(h, "%s|%s|%.0f|%s|", snap.URL, snap.Title, snap.ScrollY, vis)
	for _, c := range snap.Controls {
		writeControlHash(h, c)
	}
	return fmt.Sprintf("%016x", h.Sum64())
}

func computeScopeFingerprints(snap *DOMSnapshot) map[string]string {
	byScope := make(map[string][]Control)
	for _, c := range snap.Controls {
		key := c.ScopeKey
		if key == "" {
			key = "s_root"
		}
		byScope[key] = append(byScope[key], c)
	}
	keys := make([]string, 0, len(byScope))
	for k := range byScope {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make(map[string]string, len(keys))
	for _, k := range keys {
		h := fnv.New64a()
		scopeText := snap.ScopeTexts[k]
		if scopeText == "" && k == "s_root" {
			scopeText = snap.VisibleText
		}
		_, _ = fmt.Fprintf(h, "%s|%s|", snap.URL, scopeText)
		for _, c := range byScope[k] {
			writeControlHash(h, c)
		}
		out[k] = fmt.Sprintf("%016x", h.Sum64())
	}
	return out
}

func writeControlHash(h interface{ Write([]byte) (int, error) }, c Control) {
	val := c.Value
	if c.Type == "password" {
		val = ""
	}
	_, _ = fmt.Fprintf(h, "%d:%s:%s:%s:%s:%s:%v:%v:%v:%s|",
		c.NodeID, c.Tag, c.Type, c.Role, c.Label, val, c.Checked, c.ReadOnly, c.Selected, c.Expanded)
	for _, o := range c.Options {
		_, _ = fmt.Fprintf(h, "opt(%s,%s,%v)", o.Value, o.Text, o.Selected)
	}
}
