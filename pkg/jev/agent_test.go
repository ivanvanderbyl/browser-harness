package jev_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ivanvanderbyl/browser-harness/pkg/cdp"
	"github.com/ivanvanderbyl/browser-harness/pkg/harness"
	"github.com/ivanvanderbyl/browser-harness/pkg/jev"
)

type mockCDPFrame struct {
	ID        int64           `json:"id,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    any             `json:"result,omitempty"`
}

func startMockCDP(t *testing.T, evalHandler func(expr string) any) *harness.Harness {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn.SetReadLimit(128 << 20)
		defer conn.CloseNow()

		var mu sync.Mutex
		send := func(f mockCDPFrame) {
			b, _ := json.Marshal(f)
			mu.Lock()
			defer mu.Unlock()
			_ = conn.Write(context.Background(), websocket.MessageText, b)
		}

		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var msg mockCDPFrame
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}
			switch msg.Method {
			case "Target.getTargets":
				send(mockCDPFrame{
					ID: msg.ID,
					Result: map[string]any{
						"targetInfos": []map[string]any{
							{"targetId": "T1", "type": "page", "url": "https://flights.test"},
						},
					},
				})
			case "Target.attachToTarget":
				send(mockCDPFrame{ID: msg.ID, Result: map[string]any{"sessionId": "S1"}})
			case "Runtime.evaluate":
				var p struct {
					Expression string `json:"expression"`
				}
				_ = json.Unmarshal(msg.Params, &p)
				val := evalHandler(p.Expression)
				send(mockCDPFrame{
					ID:     msg.ID,
					Result: map[string]any{"result": map[string]any{"type": "object", "value": val}},
				})
			default:
				send(mockCDPFrame{ID: msg.ID, Result: map[string]any{}})
			}
		}
	}))
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	client, err := cdp.Dial(context.Background(), wsURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return harness.New(client)
}

func makeChoiceAnswer(criteria map[string]string, selected string) map[string]any {
	probs := make(map[string]float64, len(criteria))
	for k := range criteria {
		if k == selected {
			probs[k] = 1.0
		} else {
			probs[k] = 0.0
		}
	}
	return map[string]any{
		"type":          "choice",
		"choice":        selected,
		"confidence":    0.99,
		"probabilities": probs,
	}
}

func TestAgentHappyPathTextGenOnlyOnTypeText(t *testing.T) {
	var typedValue string
	var clicked atomic.Bool

	h := startMockCDP(t, func(expr string) any {
		switch {
		case strings.Contains(expr, "findByJevId") && strings.Contains(expr, "occluded"):
			return map[string]any{"found": true, "occluded": false, "x": 150.0, "y": 250.0}
		case strings.Contains(expr, "findByJevId") && strings.Contains(expr, "el.focus()"):
			return true
		case strings.Contains(expr, "controls: controls"):
			url := "https://flights.test"
			if clicked.Load() {
				url = "https://flights.test/results"
			}
			return map[string]any{
				"url":             url,
				"title":           "Flights",
				"viewportWidth":   1280,
				"viewportHeight":  800,
				"visibleText":     "Flights",
				"pageTextSnippet": "Flights",
				"scopeTexts":      map[string]string{"s_1": "Flights"},
				"controls": []map[string]any{
					{
						"index": 1, "nodeId": 10, "id": "n_10", "tag": "input", "type": "text", "role": "textbox",
						"label": "Destination", "value": typedValue, "operations": []string{"TYPE_TEXT", "CLICK"},
						"scopeKey": "s_1", "x": 150, "y": 250, "width": 200, "height": 32,
					},
					{
						"index": 2, "nodeId": 20, "id": "n_20", "tag": "button", "role": "button",
						"label": "Search", "operations": []string{"CLICK"},
						"scopeKey": "s_1", "x": 380, "y": 250, "width": 80, "height": 32,
					},
				},
			}
		default:
			return true
		}
	})

	var sysStep atomic.Int32
	sysSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req jev.SystemOneRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))

		n := sysStep.Add(1)
		answers := make(map[string]any)
		switch n {
		case 1:
			answers["operation"] = makeChoiceAnswer(req.Questions["operation"].Criteria, "TYPE_TEXT")
			answers["type_text_target"] = makeChoiceAnswer(req.Questions["type_text_target"].Criteria, "1")
			typedValue = "London"
		case 2:
			answers["operation"] = makeChoiceAnswer(req.Questions["operation"].Criteria, "CLICK")
			answers["click_target"] = makeChoiceAnswer(req.Questions["click_target"].Criteria, "2")
			clicked.Store(true)
		default:
			answers["operation"] = makeChoiceAnswer(req.Questions["operation"].Criteria, "DONE")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "jev-latest",
			"answers": answers,
		})
	}))
	defer sysSrv.Close()

	var textCalls atomic.Int32
	textSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		textCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": `{"text":"London","press_enter":false}`}},
			},
		})
	}))
	defer textSrv.Close()

	sysClient, err := jev.NewSystemOneClient(jev.SystemOneConfig{APIKey: "test-key", BaseURL: sysSrv.URL})
	require.NoError(t, err)
	textGen, err := jev.NewOpenAITextGenerator(jev.OpenAITextConfig{APIKey: "test-openai", BaseURL: textSrv.URL})
	require.NoError(t, err)

	var emitted []jev.StepEvent
	agent := jev.NewAgent(h, sysClient, textGen, jev.AgentConfig{
		MaxSteps:    10,
		SettleDelay: time.Millisecond,
		OnStep:      func(ev jev.StepEvent) { emitted = append(emitted, ev) },
	})

	res, err := agent.Run(context.Background(), "Search flights to London", "")
	require.NoError(t, err)
	assert.Equal(t, "done", res.Status)
	assert.Equal(t, int32(1), textCalls.Load(), "TextGenerator should be called only for TYPE_TEXT")
	require.Len(t, emitted, 3)
	assert.Equal(t, "London", emitted[0].TypedText)
}

func TestAgentStaleRetryAndLoopDetection(t *testing.T) {
	var freshChecks atomic.Int32

	h := startMockCDP(t, func(expr string) any {
		switch {
		case strings.Contains(expr, "findByJevId") && strings.Contains(expr, "occluded"):
			if freshChecks.Add(1) == 1 {
				return map[string]any{"found": false}
			}
			return map[string]any{"found": true, "occluded": false, "x": 100.0, "y": 100.0}
		case strings.Contains(expr, "controls: controls"):
			return map[string]any{
				"url":             "https://example.com",
				"title":           "Static",
				"viewportWidth":   1280,
				"viewportHeight":  720,
				"visibleText":     "Same page",
				"pageTextSnippet": "Same page",
				"scopeTexts":      map[string]string{"s_1": "Same page"},
				"controls": []map[string]any{
					{
						"index": 1, "nodeId": 10, "id": "n_10", "tag": "button", "role": "button",
						"label": "Next", "operations": []string{"CLICK"},
						"scopeKey": "s_1", "x": 100, "y": 100, "width": 50, "height": 24,
					},
				},
			}
		default:
			return true
		}
	})

	sysSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req jev.SystemOneRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "jev-latest",
			"answers": map[string]any{
				"operation":    makeChoiceAnswer(req.Questions["operation"].Criteria, "CLICK"),
				"click_target": makeChoiceAnswer(req.Questions["click_target"].Criteria, "1"),
			},
		})
	}))
	defer sysSrv.Close()

	sysClient, err := jev.NewSystemOneClient(jev.SystemOneConfig{APIKey: "k", BaseURL: sysSrv.URL})
	require.NoError(t, err)
	agent := jev.NewAgent(h, sysClient, nil, jev.AgentConfig{
		MaxSteps:         10,
		MaxStaleRetries:  2,
		LoopDetectWindow: 3,
		SettleDelay:      time.Millisecond,
	})

	res, err := agent.Run(context.Background(), "Click next", "")
	require.NoError(t, err)
	assert.Equal(t, "blocked", res.Status)
	assert.Contains(t, res.Reason, "stuck repeating")
	require.GreaterOrEqual(t, len(res.Steps), 2)
	assert.True(t, res.Steps[0].StaleRetry)
}
