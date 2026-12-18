//go:build integration

package jev_test

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ivanvanderbyl/browser-harness/pkg/jev"
)

func loadDotEnvKey(t *testing.T, names ...string) string {
	t.Helper()
	for _, name := range names {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
	}
	envPath := filepath.Join("..", "..", ".env")
	f, err := os.Open(envPath)
	if err != nil {
		return ""
	}
	defer f.Close()

	kv := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		kv[k] = v
	}
	for _, name := range names {
		if v := kv[name]; v != "" {
			return v
		}
	}
	return ""
}

func TestVercelGatewayDecisionsLive(t *testing.T) {
	key := loadDotEnvKey(t, "AI_GATEWAY_API_KEY", "VERCEL_API_KEY")
	if key == "" {
		t.Skip("AI_GATEWAY_API_KEY / VERCEL_API_KEY not set in env or .env")
	}

	client, err := jev.NewVercelDecisionsClient(jev.VercelConfig{APIKey: key})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	criteria := map[string]string{
		"CLICK": "Click the primary submit button",
		"DONE":  "Task is already complete",
	}
	resp, err := client.Decide(ctx, jev.SystemOneRequest{
		State: "Page title: Checkout. Controls: [1] <button> \"Complete Purchase\" [2] <a> \"Cancel\"",
		Questions: map[string]jev.Question{
			"operation": {
				Type:         jev.QuestionChoice,
				Instructions: "Task: Complete the purchase. Pick the next operation.",
				Criteria:     criteria,
			},
		},
	})
	require.NoError(t, err)
	opAns := resp.Answers["operation"]
	require.NoError(t, jev.ValidateChoice(opAns, map[string]struct{}{"CLICK": {}, "DONE": {}}))
	assert.Equal(t, "CLICK", opAns.Choice)
	assert.Greater(t, resp.Usage.InputTokens, 0)
}

func TestVercelGatewayEndToEndHeadlessChrome(t *testing.T) {
	key := loadDotEnvKey(t, "AI_GATEWAY_API_KEY", "VERCEL_API_KEY")
	if key == "" {
		t.Skip("AI_GATEWAY_API_KEY / VERCEL_API_KEY not set in env or .env")
	}

	pageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<!doctype html>
<html>
<head><title>Flight Search</title></head>
<body>
  <h1>Book a Flight</h1>
  <label for="dest">Destination city</label>
  <input id="dest" type="text" placeholder="Enter destination city" />
  <button id="search-btn" type="button" onclick="document.getElementById('status').textContent = 'Results for ' + document.getElementById('dest').value">Search Flights</button>
  <div id="status">Ready</div>
</body>
</html>`)
	}))
	defer pageSrv.Close()

	h, ctx := launchTestChrome(t)

	decisionClient, err := jev.NewVercelDecisionsClient(jev.VercelConfig{APIKey: key})
	require.NoError(t, err)

	textGen, err := jev.NewOpenAITextGenerator(jev.OpenAITextConfig{
		APIKey:  key,
		BaseURL: jev.DefaultVercelChatBaseURL,
		Model:   jev.DefaultVercelTextModel,
	})
	require.NoError(t, err)

	agent := jev.NewAgent(h, decisionClient, textGen, jev.AgentConfig{
		MaxSteps:    6,
		SettleDelay: 100 * time.Millisecond,
	})

	res, err := agent.Run(ctx, "Type London into the Destination city input, click Search Flights, and stop once Results for London is shown.", pageSrv.URL)
	require.NoError(t, err)
	assert.Equal(t, "done", res.Status, "expected Jev + Vercel Gateway to complete booking form, reason=%s", res.Reason)

	var statusText string
	require.NoError(t, h.EvalInto(ctx, `document.getElementById('status').textContent`, &statusText))
	assert.Equal(t, "Results for London", statusText)
}
