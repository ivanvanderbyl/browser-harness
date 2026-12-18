package jev

import (
	"context"
	_ "embed"
	"fmt"
	"hash/fnv"
	"strings"

	"github.com/ivanvanderbyl/browser-harness/pkg/harness"
)

//go:embed snapshot.js
var snapshotScript string

// SelectOption represents an option inside a <select> control.
type SelectOption struct {
	Value    string `json:"value"`
	Text     string `json:"text"`
	Selected bool   `json:"selected"`
}

// Control represents a single visible, unoccluded interactive element from the DOM snapshot.
type Control struct {
	Index       int            `json:"index"`
	ID          string         `json:"id"`
	Tag         string         `json:"tag"`
	Type        string         `json:"type,omitempty"`
	Role        string         `json:"role,omitempty"`
	Label       string         `json:"label,omitempty"`
	Placeholder string         `json:"placeholder,omitempty"`
	Value       string         `json:"value,omitempty"`
	Href        string         `json:"href,omitempty"`
	Checked     bool           `json:"checked,omitempty"`
	X           float64        `json:"x"`
	Y           float64        `json:"y"`
	Width       float64        `json:"width"`
	Height      float64        `json:"height"`
	Options     []SelectOption `json:"options,omitempty"`
}

// DOMSnapshot captures the current page state and indexed interactive controls without screenshots.
type DOMSnapshot struct {
	URL             string    `json:"url"`
	Title           string    `json:"title"`
	ViewportWidth   float64   `json:"viewportWidth"`
	ViewportHeight  float64   `json:"viewportHeight"`
	ScrollX         float64   `json:"scrollX"`
	ScrollY         float64   `json:"scrollY"`
	ScrollHeight    float64   `json:"scrollHeight"`
	PageTextSnippet string    `json:"pageTextSnippet"`
	Controls        []Control `json:"controls"`
	Fingerprint     string    `json:"fingerprint"`
}

// SnapshotDOM executes a single atomic DOM read via Harness.EvalInto and computes its fingerprint.
func SnapshotDOM(ctx context.Context, h *harness.Harness) (*DOMSnapshot, error) {
	var snap DOMSnapshot
	if err := h.EvalInto(ctx, snapshotScript, &snap); err != nil {
		return nil, fmt.Errorf("snapshot DOM: %w", err)
	}
	snap.Fingerprint = computeFingerprint(&snap)
	return &snap, nil
}

// FormatControlTable renders a compact, numbered table of controls for Jev and TextGenerator.
func FormatControlTable(snap *DOMSnapshot) string {
	if snap == nil || len(snap.Controls) == 0 {
		return "(no visible interactive controls)"
	}
	var b strings.Builder
	for _, c := range snap.Controls {
		fmt.Fprintf(&b, "[%d] %s", c.Index, FormatControlSummary(c))
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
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
	if c.Value != "" {
		fmt.Fprintf(&b, " value=%q", c.Value)
	}
	if c.Checked {
		b.WriteString(" checked")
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
	_, _ = fmt.Fprintf(h, "%s|%s|%.0f|", snap.URL, snap.Title, snap.ScrollY)
	for _, c := range snap.Controls {
		_, _ = fmt.Fprintf(h, "%s:%s:%s:%s:%v|", c.Tag, c.Type, c.Label, c.Value, c.Checked)
	}
	_, _ = fmt.Fprintf(h, "%s", snap.PageTextSnippet)
	return fmt.Sprintf("%016x", h.Sum64())
}
