//go:build integration

package jev_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ivanvanderbyl/browser-harness/internal/chrome"
	"github.com/ivanvanderbyl/browser-harness/pkg/cdp"
	"github.com/ivanvanderbyl/browser-harness/pkg/harness"
	"github.com/ivanvanderbyl/browser-harness/pkg/jev"
)

func launchTestChrome(t *testing.T) (*harness.Harness, context.Context) {
	t.Helper()
	if _, err := chrome.FindBinary(""); err != nil {
		t.Skipf("Chrome binary not available: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)

	ep, err := chrome.Discover(ctx, chrome.Config{Launch: true, Headless: true})
	require.NoError(t, err)
	t.Cleanup(func() {
		if ep.Close != nil {
			_ = ep.Close()
		}
	})

	client, err := cdp.Dial(ctx, ep.WebSocketURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	return harness.New(client), ctx
}

func TestRealHeadlessChromeHarnessAndJevLoop(t *testing.T) {
	pageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<!doctype html>
<html>
<head><title>Integration Form</title></head>
<body style="min-height: 3000px">
  <h1>Booking</h1>
  <label for="dest">Destination</label>
  <input id="dest" type="text" placeholder="Enter city" />
  <button id="go" type="button" onclick="document.getElementById('out').textContent = 'Booked: ' + document.getElementById('dest').value">Book</button>
  <div id="out">Waiting</div>
</body>
</html>`)
	}))
	defer pageSrv.Close()

	h, ctx := launchTestChrome(t)

	info, err := h.Goto(ctx, pageSrv.URL, true)
	require.NoError(t, err)
	assert.Equal(t, "Integration Form", info.Title)

	snap, err := jev.SnapshotDOM(ctx, h)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(snap.Controls), 2)

	pngBytes, mimeType, err := h.Screenshot(ctx, harness.ScreenshotOptions{Format: "png", MaxWidth: 640})
	require.NoError(t, err)
	assert.Equal(t, "image/png", mimeType)
	assert.NotEmpty(t, pngBytes)

	scrollRes, err := h.ScrollInfo(ctx, 0, 400)
	require.NoError(t, err)
	assert.Greater(t, scrollRes.ScrollY, float64(0), "expected real headless Chrome to scroll down")
	// Scroll back to top before snapshot/agent steps.
	_, err = h.ScrollInfo(ctx, 0, -400)
	require.NoError(t, err)

	var step atomic.Int32
	sysSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req jev.SystemOneRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		stateMap, _ := req.State.(map[string]any)
		pageText, _ := stateMap["page_text"].(string)

		if strings.Contains(pageText, "Booked: London") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model": "jev-latest",
				"answers": map[string]any{
					"operation": makeChoiceAnswer(req.Questions["operation"].Criteria, "DONE"),
				},
			})
			return
		}
		n := step.Add(1)
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model": "jev-latest",
				"answers": map[string]any{
					"operation":        makeChoiceAnswer(req.Questions["operation"].Criteria, "TYPE_TEXT"),
					"type_text_target": makeChoiceAnswer(req.Questions["type_text_target"].Criteria, "1"),
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "jev-latest",
			"answers": map[string]any{
				"operation":    makeChoiceAnswer(req.Questions["operation"].Criteria, "CLICK"),
				"click_target": makeChoiceAnswer(req.Questions["click_target"].Criteria, "2"),
			},
		})
	}))
	defer sysSrv.Close()

	textSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": `{"text":"London","press_enter":false}`}},
			},
		})
	}))
	defer textSrv.Close()

	sysClient, err := jev.NewSystemOneClient(jev.SystemOneConfig{APIKey: "k", BaseURL: sysSrv.URL})
	require.NoError(t, err)
	textGen, err := jev.NewOpenAITextGenerator(jev.OpenAITextConfig{APIKey: "k", BaseURL: textSrv.URL})
	require.NoError(t, err)

	agent := jev.NewAgent(h, sysClient, textGen, jev.AgentConfig{
		MaxSteps:    6,
		SettleDelay: 50 * time.Millisecond,
	})
	res, err := agent.Run(ctx, "Book London", "")
	require.NoError(t, err)
	assert.Equal(t, "done", res.Status)

	var outText string
	require.NoError(t, h.EvalInto(ctx, `document.getElementById('out').textContent`, &outText))
	assert.Equal(t, "Booked: London", outText)
}
