//go:build integration

package jev_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ivanvanderbyl/browser-harness/pkg/jev"
)

const checkGuardsHTML = `<!doctype html><title>Guard checks</title>
<style>body{margin:30px}button{width:180px;height:50px}#outside{position:absolute;top:3000px}</style>
<p id="context">Cart total: $10</p>
<button id="target" onclick="window.clicks=(window.clicks||0)+1">Continue</button>
<label>City<input id="field" value="Zurich"></label>
<label><input id="toggle" type="checkbox">Refundable</label>
<select aria-label="Category"><option>All</option><option>Design</option></select>
<p id="outside">Unrelated offscreen text</p>`

func findControlByLabel(t *testing.T, snap *jev.DOMSnapshot, label string) jev.Control {
	t.Helper()
	for _, c := range snap.Controls {
		if c.Label == label {
			return c
		}
	}
	t.Fatalf("control with label %q not found in %+v", label, snap.Controls)
	return jev.Control{}
}

func TestHeadlessChromeGuardSuite(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, checkGuardsHTML)
	}))
	defer srv.Close()

	h, ctx := launchTestChrome(t)
	_, err := h.Goto(ctx, srv.URL, true)
	require.NoError(t, err)

	// 1. Moving target clicked at current geometry without another model call.
	snap, err := jev.SnapshotDOM(ctx, h)
	require.NoError(t, err)
	targetCtrl := findControlByLabel(t, snap, "Continue")
	_, err = h.Eval(ctx, "document.querySelector('#target').style.transform='translateX(200px)'")
	require.NoError(t, err)
	fresh, err := jev.CheckFresh(ctx, h, snap, nil)
	require.NoError(t, err)
	assert.True(t, fresh, "movement should keep semantic state fresh")

	require.NoError(t, jev.ExecuteBinding(ctx, h, snap, jev.OpClick, &jev.TargetBinding{Key: "1", Control: targetCtrl}, nil))
	var clicks int
	require.NoError(t, h.EvalInto(ctx, "window.clicks", &clicks))
	assert.Equal(t, 1, clicks)

	// 2. Unrelated offscreen text does not invalidate.
	_, err = h.Eval(ctx, "document.querySelector('#outside').textContent='Updated outside the viewport'")
	require.NoError(t, err)
	fresh, err = jev.CheckFresh(ctx, h, snap, nil)
	require.NoError(t, err)
	assert.True(t, fresh, "unrelated offscreen text must not invalidate")

	// 3. Visible context, label, value, checkbox, disabled, readonly, hidden, replaced node, dropdown option invalidate.
	mutations := []struct {
		name string
		expr string
	}{
		{"visible context", "document.querySelector('#context').textContent='Cart total: $100'"},
		{"accessible label", "document.querySelector('#target').setAttribute('aria-label','Delete account')"},
		{"field property", "document.querySelector('#field').value='London'"},
		{"checkbox property", "document.querySelector('#toggle').checked=true"},
		{"disabled target", "document.querySelector('#target').disabled=true"},
		{"read-only field", "document.querySelector('#field').readOnly=true"},
		{"hidden target", "document.querySelector('#target').style.display='none'"},
		{"replaced node", "document.querySelector('#target').outerHTML=document.querySelector('#target').outerHTML"},
		{"dropdown option", "document.querySelector('select').options[1].text='Coastal'"},
	}

	for _, m := range mutations {
		t.Run("mutation_"+m.name, func(t *testing.T) {
			_, err := h.Eval(ctx, "document.querySelector('#target').style.display='block'; document.querySelector('#target').disabled=false")
			require.NoError(t, err)
			snap, err := jev.SnapshotDOM(ctx, h)
			require.NoError(t, err)
			_, err = h.Eval(ctx, m.expr)
			require.NoError(t, err)
			fresh, err := jev.CheckFresh(ctx, h, snap, nil)
			require.NoError(t, err)
			assert.False(t, fresh, "%s must invalidate whole-page freshness", m.name)
		})
	}

	// 4. Textless overlay does not alter semantic state, but MUST block click before input.
	_, err = h.Eval(ctx, "document.querySelector('#target').disabled=false; document.querySelector('#target').style.display='block'")
	require.NoError(t, err)
	snap, err = jev.SnapshotDOM(ctx, h)
	require.NoError(t, err)
	deleteAccCtrl := findControlByLabel(t, snap, "Delete account")

	_, err = h.Eval(ctx, "const cover=document.createElement('div'); cover.style.cssText='position:fixed;inset:0;z-index:9999;background:white'; document.body.append(cover)")
	require.NoError(t, err)

	fresh, err = jev.CheckFresh(ctx, h, snap, nil)
	require.NoError(t, err)
	assert.True(t, fresh, "textless overlay leaves semantic state fresh")

	err = jev.ExecuteBinding(ctx, h, snap, jev.OpClick, &jev.TargetBinding{Key: "1", Control: deleteAccCtrl}, nil)
	require.ErrorIs(t, err, jev.ErrStaleElement)

	require.NoError(t, h.EvalInto(ctx, "window.clicks", &clicks))
	assert.Equal(t, 1, clicks, "covered target must not be clicked")

	// 5. Form-scoped vs terminal freshness & native control classification.
	secondBody := `<form><p id="price">Total $10</p>
      <button type="button" id="buy">Buy</button>
      <label>Search <input id="query" role="combobox" aria-controls="suggestions"></label>
      <div role="listbox" id="suggestions"></div>
      <label><input id="check" type="checkbox">Enabled</label>
      <label><input id="radio" type="radio">Choice</label>
      <input id="readonly" aria-label="Read only" readonly>
      <input id="secret" type="password" value="never expose this">
      <button id="off" disabled>Disabled</button>
      <select id="category" aria-label="Category">
        <option>All</option><option>Design</option><option disabled>Unavailable</option>
      </select></form><aside id="unrelated">News</aside>`
	bodyJSON, err := json.Marshal(secondBody)
	require.NoError(t, err)
	_, err = h.Eval(ctx, "document.body.innerHTML="+string(bodyJSON))
	require.NoError(t, err)

	snap, err = jev.SnapshotDOM(ctx, h)
	require.NoError(t, err)
	buyCtrl := findControlByLabel(t, snap, "Buy")

	// Unrelated <aside> update accepted by action-specific guard, rejected by terminal guard.
	_, err = h.Eval(ctx, "document.querySelector('#unrelated').textContent='New unrelated news'")
	require.NoError(t, err)
	buyFresh, err := jev.CheckFresh(ctx, h, snap, &buyCtrl)
	require.NoError(t, err)
	assert.True(t, buyFresh, "action-specific guard should accept unrelated visible <aside> update")
	termFresh, err := jev.CheckFresh(ctx, h, snap, nil)
	require.NoError(t, err)
	assert.False(t, termFresh, "terminal guard must reject unrelated visible update")

	// Form-local mutations invalidate action-specific guard.
	for _, fm := range []struct {
		name string
		expr string
	}{
		{"nearby price", "document.querySelector('#price').textContent='Total $100'"},
		{"form value", "document.querySelector('#query').value='changed'"},
		{"form toggle", "document.querySelector('#check').checked=true"},
		{"target replacement", "document.querySelector('#buy').outerHTML=document.querySelector('#buy').outerHTML"},
	} {
		t.Run("form_"+fm.name, func(t *testing.T) {
			s, err := jev.SnapshotDOM(ctx, h)
			require.NoError(t, err)
			buy := findControlByLabel(t, s, "Buy")
			_, err = h.Eval(ctx, fm.expr)
			require.NoError(t, err)
			ok, err := jev.CheckFresh(ctx, h, s, &buy)
			require.NoError(t, err)
			assert.False(t, ok, "%s must invalidate action-specific guard", fm.name)
		})
	}

	// 6. Native controls expose only supported operations and safe values.
	snap, err = jev.SnapshotDOM(ctx, h)
	require.NoError(t, err)
	checkCtrl := findControlByLabel(t, snap, "Enabled")
	radioCtrl := findControlByLabel(t, snap, "Choice")
	roCtrl := findControlByLabel(t, snap, "Read only")
	assert.Equal(t, []jev.Operation{jev.OpClick}, checkCtrl.Operations)
	assert.Equal(t, []jev.Operation{jev.OpClick}, radioCtrl.Operations)
	assert.Equal(t, []jev.Operation{jev.OpClick}, roCtrl.Operations)

	for _, c := range snap.Controls {
		assert.NotEqual(t, "Disabled", c.Label, "disabled controls must be excluded")
		assert.NotEqual(t, "never expose this", c.Value, "password values must never be exposed")
	}

	catCtrl := findControlByLabel(t, snap, "Category")
	selectable := catCtrl.SelectableOptions()
	require.Len(t, selectable, 1)
	assert.Equal(t, "Design", selectable[0].Value)

	// 7. Native dropdown selects an observed option.
	require.NoError(t, jev.ExecuteBinding(ctx, h, snap, jev.OpSelect, &jev.TargetBinding{
		Key:         "1:1",
		Control:     catCtrl,
		OptionValue: "Design",
	}, nil))
	var selectedCat string
	require.NoError(t, h.EvalInto(ctx, "document.querySelector('#category').value", &selectedCat))
	assert.Equal(t, "Design", selectedCat)

	// 8. Real text input waits for asynchronous combobox suggestions.
	_, err = h.Eval(ctx, "document.querySelector('#query').addEventListener('input',()=>setTimeout(()=>{document.querySelector('#suggestions').innerHTML='<div role=option>Generated</div>'},60))")
	require.NoError(t, err)
	snap, err = jev.SnapshotDOM(ctx, h)
	require.NoError(t, err)
	queryCtrl := findControlByLabel(t, snap, "Search")
	require.NoError(t, jev.ExecuteBinding(ctx, h, snap, jev.OpTypeText, &jev.TargetBinding{Key: "1", Control: queryCtrl}, &jev.TextResult{Text: "Generated"}))

	var typedVal string
	require.NoError(t, h.EvalInto(ctx, "document.querySelector('#query').value", &typedVal))
	assert.Equal(t, "Generated", typedVal)

	snapAfter, err := jev.SnapshotDOM(ctx, h)
	require.NoError(t, err)
	var sawOption bool
	for _, c := range snapAfter.Controls {
		if c.Role == "option" && c.Label == "Generated" {
			sawOption = true
		}
	}
	assert.True(t, sawOption, "combobox should reveal async role=option suggestion")

	// 9. Navigation invalidates the old document.
	_, err = h.Goto(ctx, "about:blank", false)
	require.NoError(t, err)
	select {
	case <-time.After(100 * time.Millisecond):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	navFresh, err := jev.CheckFresh(ctx, h, snapAfter, &queryCtrl)
	require.NoError(t, err)
	assert.False(t, navFresh, "navigation must invalidate old document")
}
