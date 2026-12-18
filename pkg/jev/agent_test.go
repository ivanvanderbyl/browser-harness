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
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return harness.New(client)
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
				"url":            url,
				"title":          "Flights",
				"viewportWidth":  1280,
				"viewportHeight": 800,
				"controls": []map[string]any{
					{"index": 0, "id": "j_1_0", "tag": "input", "type": "text", "label": "Destination", "value": typedValue, "x": 150, "y": 250, "width": 200, "height": 32},
					{"index": 1, "id": "j_1_1", "tag": "button", "label": "Search", "x": 380, "y": 250, "width": 80, "height": 32},
				},
			}
		default:
			return true
		}
	})

	// Intercept Input.insertText / Click by checking step count on SystemOne mock.
	var sysStep atomic.Int32
	sysSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := sysStep.Add(1)
		var answers map[string]any
		switch n {
		case 1:
			answers = map[string]any{
				"operation": map[string]any{"type": "choice", "choice": "TYPE_TEXT", "confidence": 0.99},
				"target":    map[string]any{"type": "choice", "choice": "0", "confidence": 0.98},
			}
			typedValue = "London"
		case 2:
			answers = map[string]any{
				"operation": map[string]any{"type": "choice", "choice": "CLICK", "confidence": 0.97},
				"target":    map[string]any{"type": "choice", "choice": "1", "confidence": 0.96},
			}
			clicked.Store(true)
		default:
			answers = map[string]any{
				"operation": map[string]any{"type": "choice", "choice": "DONE", "confidence": 0.99},
			}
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

	sysClient, err := jev.NewSystemOneClient(jev.SystemOneConfig{
		APIKey:  "test-key",
		BaseURL: sysSrv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	textGen, err := jev.NewOpenAITextGenerator(jev.OpenAITextConfig{
		APIKey:  "test-openai",
		BaseURL: textSrv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}

	var emitted []jev.StepEvent
	agent := jev.NewAgent(h, sysClient, textGen, jev.AgentConfig{
		MaxSteps:    10,
		SettleDelay: time.Millisecond,
		OnStep: func(ev jev.StepEvent) {
			emitted = append(emitted, ev)
		},
	})

	res, err := agent.Run(context.Background(), "Search flights to London", "")
	if err != nil {
		t.Fatalf("Agent.Run failed: %v", err)
	}
	if res.Status != "done" {
		t.Fatalf("expected status done, got %q (%s)", res.Status, res.Reason)
	}
	if textCalls.Load() != 1 {
		t.Fatalf("expected TextGenerator called exactly 1 time (TYPE_TEXT only), got %d", textCalls.Load())
	}
	if len(emitted) != 3 {
		t.Fatalf("expected 3 OnStep events, got %d", len(emitted))
	}
	if emitted[0].TypedText != "London" {
		t.Fatalf("expected step 1 TypedText=London, got %q", emitted[0].TypedText)
	}
}

func TestAgentStaleRetryAndLoopDetection(t *testing.T) {
	var freshChecks atomic.Int32

	h := startMockCDP(t, func(expr string) any {
		switch {
		case strings.Contains(expr, "findByJevId") && strings.Contains(expr, "occluded"):
			if freshChecks.Add(1) == 1 {
				return map[string]any{"found": false} // First click sees stale DOM
			}
			return map[string]any{"found": true, "occluded": false, "x": 100.0, "y": 100.0}
		case strings.Contains(expr, "controls: controls"):
			return map[string]any{
				"url":             "https://example.com",
				"title":           "Static",
				"viewportWidth":   1280,
				"viewportHeight":  720,
				"pageTextSnippet": "Same page",
				"controls": []map[string]any{
					{"index": 0, "id": "j_1_0", "tag": "button", "label": "Next", "x": 100, "y": 100, "width": 50, "height": 24},
				},
			}
		default:
			return true
		}
	})

	// System One always says CLICK 0.
	sysSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "jev-latest",
			"answers": map[string]any{
				"operation": map[string]any{"type": "choice", "choice": "CLICK", "confidence": 0.9},
				"target":    map[string]any{"type": "choice", "choice": "0", "confidence": 0.9},
			},
		})
	}))
	defer sysSrv.Close()

	sysClient, _ := jev.NewSystemOneClient(jev.SystemOneConfig{APIKey: "k", BaseURL: sysSrv.URL})
	agent := jev.NewAgent(h, sysClient, nil, jev.AgentConfig{
		MaxSteps:         10,
		MaxStaleRetries:  2,
		LoopDetectWindow: 3,
		SettleDelay:      time.Millisecond,
	})

	res, err := agent.Run(context.Background(), "Click next", "")
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Status != "blocked" || !strings.Contains(res.Reason, "stuck repeating") {
		t.Fatalf("expected loop-detection blocked, got status=%q reason=%q", res.Status, res.Reason)
	}
	if len(res.Steps) < 2 || !res.Steps[0].StaleRetry {
		t.Fatalf("expected step 1 to record StaleRetry=true, got %+v", res.Steps)
	}
}
