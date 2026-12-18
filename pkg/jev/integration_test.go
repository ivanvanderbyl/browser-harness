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

	"github.com/ivanvanderbyl/browser-harness/internal/chrome"
	"github.com/ivanvanderbyl/browser-harness/pkg/cdp"
	"github.com/ivanvanderbyl/browser-harness/pkg/harness"
	"github.com/ivanvanderbyl/browser-harness/pkg/jev"
)

func TestRealHeadlessChromeHarnessAndJevLoop(t *testing.T) {
	if _, err := chrome.FindBinary(""); err != nil {
		t.Skipf("Chrome binary not available: %v", err)
	}

	pageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<!doctype html>
<html>
<head><title>Integration Form</title></head>
<body>
  <h1>Booking</h1>
  <label for="dest">Destination</label>
  <input id="dest" type="text" placeholder="Enter city" />
  <button id="go" type="button" onclick="document.getElementById('out').textContent = 'Booked: ' + document.getElementById('dest').value">Book</button>
  <div id="out">Waiting</div>
</body>
</html>`)
	}))
	defer pageSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	ep, err := chrome.Discover(ctx, chrome.Config{Launch: true, Headless: true})
	if err != nil {
		t.Fatalf("chrome.Discover launch failed: %v", err)
	}
	defer func() {
		if ep.Close != nil {
			_ = ep.Close()
		}
	}()

	client, err := cdp.Dial(ctx, ep.WebSocketURL)
	if err != nil {
		t.Fatalf("cdp.Dial failed: %v", err)
	}
	defer client.Close()

	h := harness.New(client)

	info, err := h.Goto(ctx, pageSrv.URL, true)
	if err != nil {
		t.Fatalf("Goto failed: %v", err)
	}
	if info.Title != "Integration Form" {
		t.Fatalf("unexpected title: %q", info.Title)
	}

	snap, err := jev.SnapshotDOM(ctx, h)
	if err != nil {
		t.Fatalf("SnapshotDOM failed: %v", err)
	}
	if len(snap.Controls) < 2 {
		t.Fatalf("expected at least 2 controls in snapshot, got %+v", snap.Controls)
	}

	pngBytes, mimeType, err := h.Screenshot(ctx, harness.ScreenshotOptions{Format: "png", MaxWidth: 640})
	if err != nil || mimeType != "image/png" || len(pngBytes) == 0 {
		t.Fatalf("Screenshot failed: len=%d mime=%s err=%v", len(pngBytes), mimeType, err)
	}

	// Drive real Chrome with Agent.Run: TYPE_TEXT -> CLICK -> DONE.
	var step atomic.Int32
	sysSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			State struct {
				PageText string `json:"page_text"`
			} `json:"state"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		if strings.Contains(req.State.PageText, "Booked: London") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model":   "jev-latest",
				"answers": map[string]any{"operation": map[string]any{"type": "choice", "choice": "DONE", "confidence": 0.99}},
			})
			return
		}
		n := step.Add(1)
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model": "jev-latest",
				"answers": map[string]any{
					"operation": map[string]any{"type": "choice", "choice": "TYPE_TEXT", "confidence": 0.99},
					"target":    map[string]any{"type": "choice", "choice": "0", "confidence": 0.99},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "jev-latest",
			"answers": map[string]any{
				"operation": map[string]any{"type": "choice", "choice": "CLICK", "confidence": 0.99},
				"target":    map[string]any{"type": "choice", "choice": "1", "confidence": 0.99},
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
	if err != nil {
		t.Fatal(err)
	}
	textGen, err := jev.NewOpenAITextGenerator(jev.OpenAITextConfig{APIKey: "k", BaseURL: textSrv.URL})
	if err != nil {
		t.Fatal(err)
	}

	agent := jev.NewAgent(h, sysClient, textGen, jev.AgentConfig{
		MaxSteps:    6,
		SettleDelay: 50 * time.Millisecond,
	})
	res, err := agent.Run(ctx, "Book London", "")
	if err != nil {
		t.Fatalf("Agent.Run failed: %v", err)
	}
	if res.Status != "done" {
		t.Fatalf("expected status done, got %q (%s)", res.Status, res.Reason)
	}

	var outText string
	if err := h.EvalInto(ctx, `document.getElementById('out').textContent`, &outText); err != nil {
		t.Fatal(err)
	}
	if outText != "Booked: London" {
		t.Fatalf("expected 'Booked: London', got %q", outText)
	}
}
