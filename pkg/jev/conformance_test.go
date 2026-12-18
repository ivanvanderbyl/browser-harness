package jev_test

import (
	"context"
	"encoding/json"
	"math"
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

func sampleSnapshot() *jev.DOMSnapshot {
	snap := &jev.DOMSnapshot{
		URL:             "https://example.test/",
		Title:           "Search",
		ViewportWidth:   1280,
		ViewportHeight:  720,
		VisibleText:     "Search",
		PageTextSnippet: "Search",
		ScopeTexts:      map[string]string{"s_1": "Search"},
		Controls: []jev.Control{
			{
				Index: 1, NodeID: 10, ID: "n_10", Tag: "input", Type: "text", Role: "textbox",
				Label: "Search", Operations: []jev.Operation{jev.OpTypeText, jev.OpClick},
				ScopeKey: "s_1", X: 100, Y: 100, Width: 200, Height: 30,
			},
			{
				Index: 2, NodeID: 20, ID: "n_20", Tag: "button", Role: "button",
				Label: "Go", Operations: []jev.Operation{jev.OpClick},
				ScopeKey: "s_1", X: 330, Y: 100, Width: 60, Height: 30,
			},
		},
	}
	jev.FinalizeSnapshot(snap)
	return snap
}

func TestValidateChoiceRejectsInvalidMutations(t *testing.T) {
	validIDs := map[string]struct{}{"a": {}, "b": {}}
	base := func() jev.Answer {
		return jev.Answer{
			Type:          jev.QuestionChoice,
			Choice:        "a",
			Confidence:    1.0,
			Probabilities: map[string]float64{"a": 1.0, "b": 0.0},
		}
	}

	mutations := []struct {
		name   string
		mutate func(*jev.Answer)
	}{
		{"unknown", func(a *jev.Answer) { a.Choice = "invented" }},
		{"nan", func(a *jev.Answer) { a.Probabilities["a"] = math.NaN() }},
		{"missing", func(a *jev.Answer) { delete(a.Probabilities, "b") }},
		{"negative", func(a *jev.Answer) { a.Probabilities["b"] = -1 }},
		{"non_max", func(a *jev.Answer) { a.Choice = "b" }},
		{"confidence", func(a *jev.Answer) { a.Confidence = 5 }},
		{"sum_mismatch", func(a *jev.Answer) { a.Probabilities["a"] = 0.5 }},
	}

	require.NoError(t, jev.ValidateChoice(base(), validIDs))
	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			a := base()
			tc.mutate(&a)
			err := jev.ValidateChoice(a, validIDs)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid decision response")
		})
	}
}

func TestActionSpaceOneIndexPerNodeWithOperationSpecificTargets(t *testing.T) {
	snap := sampleSnapshot()
	space := jev.BuildActionSpace(snap)

	assert.Contains(t, space.Operations, "CLICK")
	assert.Contains(t, space.Operations, "TYPE_TEXT")
	assert.Contains(t, space.Operations, "WAIT")
	assert.NotContains(t, space.Operations, "SELECT")

	assert.Len(t, space.Targets[jev.OpTypeText], 1)
	assert.Equal(t, "n_10", space.Targets[jev.OpTypeText]["1"].Control.ID)

	assert.Len(t, space.Targets[jev.OpClick], 2)
	assert.Equal(t, "n_10", space.Targets[jev.OpClick]["1"].Control.ID)
	assert.Equal(t, "n_20", space.Targets[jev.OpClick]["2"].Control.ID)
}

func TestAllHeadsAreOneRequestAndOnlyMatchingHeadExecutes(t *testing.T) {
	snap := sampleSnapshot()
	var reqCount int
	var gotReq jev.SystemOneRequest

	h := startMockCDP(t, func(expr string) any {
		if strings.Contains(expr, "findByJevId") && strings.Contains(expr, "occluded") {
			return map[string]any{"found": true, "occluded": false, "x": 100.0, "y": 100.0}
		}
		if strings.Contains(expr, "controls: controls") {
			return snap
		}
		return true
	})

	var step atomic.Int32
	decisionClient := decisionFunc(func(ctx context.Context, req jev.SystemOneRequest) (*jev.SystemOneResponse, error) {
		if step.Add(1) == 1 {
			reqCount++
			gotReq = req
			// Note: click_target has an invented choice, but operation is TYPE_TEXT,
			// so only type_text_target is validated and executed!
			return &jev.SystemOneResponse{
				Model: "test",
				Answers: map[string]jev.Answer{
					"operation": {
						Type:          jev.QuestionChoice,
						Choice:        "TYPE_TEXT",
						Confidence:    1.0,
						Probabilities: uniformExcept(req.Questions["operation"].Criteria, "TYPE_TEXT"),
					},
					"type_text_target": {
						Type:          jev.QuestionChoice,
						Choice:        "1",
						Confidence:    1.0,
						Probabilities: map[string]float64{"1": 1.0},
					},
					"click_target": {
						Type:          jev.QuestionChoice,
						Choice:        "invented",
						Confidence:    1.0,
						Probabilities: map[string]float64{"invented": 1.0},
					},
				},
			}, nil
		}
		return &jev.SystemOneResponse{
			Model: "test",
			Answers: map[string]jev.Answer{
				"operation": {
					Type:          jev.QuestionChoice,
					Choice:        "DONE",
					Confidence:    1.0,
					Probabilities: uniformExcept(req.Questions["operation"].Criteria, "DONE"),
				},
			},
		}, nil
	})

	tg := textGenFunc(func(ctx context.Context, req jev.TextRequest) (*jev.TextResult, error) {
		return &jev.TextResult{Text: "golang"}, nil
	})

	agent := jev.NewAgent(h, decisionClient, tg, jev.AgentConfig{SettleDelay: time.Millisecond})
	res, err := agent.Run(context.Background(), "Find a book", "")
	require.NoError(t, err)
	assert.Equal(t, "done", res.Status)
	assert.Equal(t, 1, reqCount)
	assert.Contains(t, gotReq.Questions, "operation")
	assert.Contains(t, gotReq.Questions, "click_target")
	assert.Contains(t, gotReq.Questions, "type_text_target")
}

func TestClickCannotConsumeTextTarget(t *testing.T) {
	snap := sampleSnapshot()
	h := startMockCDP(t, func(expr string) any { return snap })

	decisionClient := decisionFunc(func(ctx context.Context, req jev.SystemOneRequest) (*jev.SystemOneResponse, error) {
		return &jev.SystemOneResponse{
			Model: "test",
			Answers: map[string]jev.Answer{
				"operation": {
					Type:          jev.QuestionChoice,
					Choice:        "CLICK",
					Confidence:    1.0,
					Probabilities: uniformExcept(req.Questions["operation"].Criteria, "CLICK"),
				},
				"type_text_target": {
					Type:          jev.QuestionChoice,
					Choice:        "1",
					Confidence:    1.0,
					Probabilities: map[string]float64{"1": 1.0},
				},
				"click_target": {
					Type:          jev.QuestionChoice,
					Choice:        "999",
					Confidence:    1.0,
					Probabilities: map[string]float64{"1": 0, "2": 0, "999": 1.0},
				},
			},
		}, nil
	})

	agent := jev.NewAgent(h, decisionClient, nil, jev.AgentConfig{})
	_, err := agent.Run(context.Background(), "Click", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid decision response")
}

func TestMissingTextCredentialStopsBeforeGuessing(t *testing.T) {
	for _, k := range []string{"TEXT_MODEL_API_KEY", "OPENAI_API_KEY", "AI_GATEWAY_API_KEY", "VERCEL_API_KEY"} {
		t.Setenv(k, "")
	}
	_, err := jev.NewOpenAITextGenerator(jev.OpenAITextConfig{})
	require.Error(t, err)

	snap := sampleSnapshot()
	var inputDispatched atomic.Bool
	h := startMockCDP(t, func(expr string) any {
		if strings.Contains(expr, "controls: controls") {
			return snap
		}
		inputDispatched.Store(true)
		return true
	})

	decisionClient := decisionFunc(func(ctx context.Context, req jev.SystemOneRequest) (*jev.SystemOneResponse, error) {
		return &jev.SystemOneResponse{
			Model: "test",
			Answers: map[string]jev.Answer{
				"operation": {
					Type:          jev.QuestionChoice,
					Choice:        "TYPE_TEXT",
					Confidence:    1.0,
					Probabilities: uniformExcept(req.Questions["operation"].Criteria, "TYPE_TEXT"),
				},
				"type_text_target": {
					Type:          jev.QuestionChoice,
					Choice:        "1",
					Confidence:    1.0,
					Probabilities: map[string]float64{"1": 1.0},
				},
			},
		}, nil
	})

	agent := jev.NewAgent(h, decisionClient, nil, jev.AgentConfig{})
	_, err = agent.Run(context.Background(), "Type something", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TextGenerator is required")
	assert.False(t, inputDispatched.Load())
}

func TestGeneratedTextReusedOnlyForIdenticalRetryContext(t *testing.T) {
	snap := sampleSnapshot()
	var freshChecks atomic.Int32

	h := startMockCDP(t, func(expr string) any {
		if strings.Contains(expr, "findByJevId") && strings.Contains(expr, "occluded") {
			// First attempt is stale; second succeeds.
			if freshChecks.Add(1) == 1 {
				return map[string]any{"found": false}
			}
			return map[string]any{"found": true, "occluded": false, "x": 100.0, "y": 100.0}
		}
		if strings.Contains(expr, "controls: controls") {
			return snap
		}
		return true
	})

	var step atomic.Int32
	decisionClient := decisionFunc(func(ctx context.Context, req jev.SystemOneRequest) (*jev.SystemOneResponse, error) {
		if step.Add(1) <= 2 {
			return &jev.SystemOneResponse{
				Model: "test",
				Answers: map[string]jev.Answer{
					"operation": {
						Type:          jev.QuestionChoice,
						Choice:        "TYPE_TEXT",
						Confidence:    1.0,
						Probabilities: uniformExcept(req.Questions["operation"].Criteria, "TYPE_TEXT"),
					},
					"type_text_target": {
						Type:          jev.QuestionChoice,
						Choice:        "1",
						Confidence:    1.0,
						Probabilities: map[string]float64{"1": 1.0},
					},
				},
			}, nil
		}
		return &jev.SystemOneResponse{
			Model: "test",
			Answers: map[string]jev.Answer{
				"operation": {
					Type:          jev.QuestionChoice,
					Choice:        "DONE",
					Confidence:    1.0,
					Probabilities: uniformExcept(req.Questions["operation"].Criteria, "DONE"),
				},
			},
		}, nil
	})

	var tgCalls atomic.Int32
	tg := textGenFunc(func(ctx context.Context, req jev.TextRequest) (*jev.TextResult, error) {
		tgCalls.Add(1)
		return &jev.TextResult{Text: "Zurich"}, nil
	})

	agent := jev.NewAgent(h, decisionClient, tg, jev.AgentConfig{SettleDelay: time.Millisecond})
	res, err := agent.Run(context.Background(), "Type Zurich", "")
	require.NoError(t, err)
	assert.Equal(t, "done", res.Status)
	assert.Equal(t, int32(1), tgCalls.Load(), "identical stale retry context must reuse cached text")
}

func TestChangedFieldContextDoesNotReuseGeneratedText(t *testing.T) {
	var obsCount atomic.Int32
	var freshChecks atomic.Int32

	h := startMockCDP(t, func(expr string) any {
		if strings.Contains(expr, "findByJevId") && strings.Contains(expr, "occluded") {
			if freshChecks.Add(1) == 1 {
				return map[string]any{"found": false}
			}
			return map[string]any{"found": true, "occluded": false, "x": 100.0, "y": 100.0}
		}
		if strings.Contains(expr, "controls: controls") {
			snap := sampleSnapshot()
			// On second snapshot (after stale retry), visible context changed!
			if obsCount.Add(1) >= 3 {
				snap.VisibleText = "Different page context"
				snap.PageTextSnippet = "Different page context"
				snap.ScopeTexts["s_1"] = "Different page context"
				jev.FinalizeSnapshot(snap)
			}
			return snap
		}
		return true
	})

	var step atomic.Int32
	decisionClient := decisionFunc(func(ctx context.Context, req jev.SystemOneRequest) (*jev.SystemOneResponse, error) {
		if step.Add(1) <= 2 {
			return &jev.SystemOneResponse{
				Model: "test",
				Answers: map[string]jev.Answer{
					"operation": {
						Type:          jev.QuestionChoice,
						Choice:        "TYPE_TEXT",
						Confidence:    1.0,
						Probabilities: uniformExcept(req.Questions["operation"].Criteria, "TYPE_TEXT"),
					},
					"type_text_target": {
						Type:          jev.QuestionChoice,
						Choice:        "1",
						Confidence:    1.0,
						Probabilities: map[string]float64{"1": 1.0},
					},
				},
			}, nil
		}
		return &jev.SystemOneResponse{
			Model: "test",
			Answers: map[string]jev.Answer{
				"operation": {
					Type:          jev.QuestionChoice,
					Choice:        "DONE",
					Confidence:    1.0,
					Probabilities: uniformExcept(req.Questions["operation"].Criteria, "DONE"),
				},
			},
		}, nil
	})

	var tgCalls atomic.Int32
	tg := textGenFunc(func(ctx context.Context, req jev.TextRequest) (*jev.TextResult, error) {
		tgCalls.Add(1)
		return &jev.TextResult{Text: "Zurich"}, nil
	})

	agent := jev.NewAgent(h, decisionClient, tg, jev.AgentConfig{SettleDelay: time.Millisecond})
	res, err := agent.Run(context.Background(), "Type Zurich", "")
	require.NoError(t, err)
	assert.Equal(t, "done", res.Status)
	assert.Equal(t, int32(2), tgCalls.Load(), "changed page context must invalidate cached generated text")
}

func TestLoadingWaitsDoNotTriggerLoopStop(t *testing.T) {
	snap := sampleSnapshot()
	h := startMockCDP(t, func(expr string) any { return snap })

	var step atomic.Int32
	decisionClient := decisionFunc(func(ctx context.Context, req jev.SystemOneRequest) (*jev.SystemOneResponse, error) {
		if step.Add(1) <= 5 {
			return &jev.SystemOneResponse{
				Model: "test",
				Answers: map[string]jev.Answer{
					"operation": {
						Type:          jev.QuestionChoice,
						Choice:        "WAIT",
						Confidence:    1.0,
						Probabilities: uniformExcept(req.Questions["operation"].Criteria, "WAIT"),
					},
				},
			}, nil
		}
		return &jev.SystemOneResponse{
			Model: "test",
			Answers: map[string]jev.Answer{
				"operation": {
					Type:          jev.QuestionChoice,
					Choice:        "DONE",
					Confidence:    1.0,
					Probabilities: uniformExcept(req.Questions["operation"].Criteria, "DONE"),
				},
			},
		}, nil
	})

	// Zero-duration wait test by canceling/short timeout or letting WAIT complete.
	// Since WAIT sleeps 750ms, run 2 WAITs + DONE? Better: test with LoopDetectWindow: 2 and 2 WAITs would trigger loop if WAIT counted!
	// Let's keep 2 WAITs (1.5s) -> LoopDetectWindow=2 must NOT trigger BLOCKED.
	agent := jev.NewAgent(h, decisionClient, nil, jev.AgentConfig{
		MaxSteps:         10,
		LoopDetectWindow: 2,
		SettleDelay:      time.Millisecond,
	})

	// Override step threshold to 3 WAITs -> 1 DONE (~2.25s).
	step.Store(2)
	res, err := agent.Run(context.Background(), "Wait for page to load", "")
	require.NoError(t, err)
	assert.Equal(t, "done", res.Status)
	assert.Len(t, res.Steps, 4)
}

func TestObservationIsOneAtomicBrowserRead(t *testing.T) {
	var evalCount atomic.Int32
	var methods []string
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn.SetReadLimit(128 << 20)
		defer conn.CloseNow()
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var msg mockCDPFrame
			_ = json.Unmarshal(data, &msg)
			mu.Lock()
			methods = append(methods, msg.Method)
			mu.Unlock()
			switch msg.Method {
			case "Target.getTargets":
				b, _ := json.Marshal(mockCDPFrame{ID: msg.ID, Result: map[string]any{
					"targetInfos": []map[string]any{{"targetId": "T1", "type": "page", "url": "https://example.test/"}},
				}})
				_ = conn.Write(context.Background(), websocket.MessageText, b)
			case "Target.attachToTarget":
				b, _ := json.Marshal(mockCDPFrame{ID: msg.ID, Result: map[string]any{"sessionId": "S1"}})
				_ = conn.Write(context.Background(), websocket.MessageText, b)
			case "Runtime.evaluate":
				evalCount.Add(1)
				b, _ := json.Marshal(mockCDPFrame{ID: msg.ID, Result: map[string]any{
					"result": map[string]any{"type": "object", "value": sampleSnapshot()},
				}})
				_ = conn.Write(context.Background(), websocket.MessageText, b)
			}
		}
	}))
	defer srv.Close()

	client, err := cdp.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"))
	require.NoError(t, err)
	defer client.Close()

	h := harness.New(client)
	_, _, err = h.ActiveSession(context.Background())
	require.NoError(t, err)

	mu.Lock()
	methods = nil
	mu.Unlock()

	snap, err := jev.SnapshotDOM(context.Background(), h)
	require.NoError(t, err)
	assert.Len(t, snap.Controls, 2)
	assert.Equal(t, int32(1), evalCount.Load())

	mu.Lock()
	assert.Equal(t, []string{"Runtime.evaluate"}, methods)
	mu.Unlock()
}

func TestExecutorRejectsStalePageBeforeInput(t *testing.T) {
	snap := sampleSnapshot()
	var inputDispatched atomic.Bool

	h := startMockCDP(t, func(expr string) any {
		if strings.Contains(expr, "controls: controls") {
			changed := sampleSnapshot()
			changed.VisibleText = "Price changed!"
			changed.ScopeTexts["s_1"] = "Price changed!"
			jev.FinalizeSnapshot(changed)
			return changed
		}
		inputDispatched.Store(true)
		return true
	})

	binding := &jev.TargetBinding{Key: "1", Control: snap.Controls[0]}
	err := jev.ExecuteBinding(context.Background(), h, snap, jev.OpClick, binding, nil)
	require.ErrorIs(t, err, jev.ErrStaleElement)
	assert.False(t, inputDispatched.Load(), "must reject stale page before dispatching input")
}

func TestInterruptedDropdownMutationCannotBeRetriedAsStale(t *testing.T) {
	cases := []struct {
		name   string
		result map[string]any
	}{
		{
			name: "exceptionDetails",
			result: map[string]any{
				"exceptionDetails": map[string]any{
					"exceptionId": 1,
					"text":        "Execution context destroyed",
				},
			},
		},
		{
			name:   "empty_result",
			result: map[string]any{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var evalCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer conn.CloseNow()
				for {
					_, data, err := conn.Read(r.Context())
					if err != nil {
						return
					}
					var msg mockCDPFrame
					_ = json.Unmarshal(data, &msg)
					var res any
					switch msg.Method {
					case "Target.getTargets":
						res = map[string]any{"targetInfos": []map[string]any{{"targetId": "T1", "type": "page"}}}
					case "Target.attachToTarget":
						res = map[string]any{"sessionId": "S1"}
					case "Runtime.evaluate":
						evalCalls.Add(1)
						res = tc.result
					}
					b, _ := json.Marshal(mockCDPFrame{ID: msg.ID, Result: res})
					_ = conn.Write(context.Background(), websocket.MessageText, b)
				}
			}))
			defer srv.Close()

			client, err := cdp.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"))
			require.NoError(t, err)
			defer client.Close()

			err = jev.SetSelectOptionByValue(context.Background(), harness.New(client), "n_10", "Design")
			var ddErr *jev.DropdownExecutionError
			require.ErrorAs(t, err, &ddErr)
			assert.NotErrorIs(t, err, jev.ErrStaleElement)
			assert.Equal(t, int32(1), evalCalls.Load())
		})
	}
}

func TestFingerprintTracksValuesAndIdentityNotScreenshots(t *testing.T) {
	s1 := sampleSnapshot()
	s2 := sampleSnapshot()
	assert.Equal(t, s1.Fingerprint, s2.Fingerprint)

	s2.Controls[0].NodeID = 99
	jev.FinalizeSnapshot(s2)
	assert.NotEqual(t, s1.Fingerprint, s2.Fingerprint)
}

func TestTextHelperRejectsInvalidValues(t *testing.T) {
	invalidPayloads := []string{
		"Thinking: Zurich",
		`{"text":null}`,
		`{"text":"Zurich","extra":true}`,
		`{"text":123}`,
	}

	for _, content := range invalidPayloads {
		t.Run(content, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{
						{"message": map[string]string{"content": content}},
					},
				})
			}))
			defer srv.Close()

			tg, err := jev.NewOpenAITextGenerator(jev.OpenAITextConfig{
				APIKey:  "test",
				BaseURL: srv.URL,
			})
			require.NoError(t, err)

			_, err = tg.GenerateText(context.Background(), jev.TextRequest{Task: "Find a flight"})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "nothing typed")
		})
	}
}

func TestNavigationDuringPredictionReobservesWithoutAction(t *testing.T) {
	var obs atomic.Int32
	var inputDispatched atomic.Bool

	h := startMockCDP(t, func(expr string) any {
		if strings.Contains(expr, "controls: controls") {
			n := obs.Add(1)
			snap := sampleSnapshot()
			if n >= 2 {
				// Page navigated mid-prediction.
				snap.URL = "https://example.test/next"
				jev.FinalizeSnapshot(snap)
			}
			return snap
		}
		inputDispatched.Store(true)
		return true
	})

	var step atomic.Int32
	decisionClient := decisionFunc(func(ctx context.Context, req jev.SystemOneRequest) (*jev.SystemOneResponse, error) {
		if step.Add(1) == 1 {
			return &jev.SystemOneResponse{
				Model: "test",
				Answers: map[string]jev.Answer{
					"operation": {
						Type:          jev.QuestionChoice,
						Choice:        "DONE",
						Confidence:    1.0,
						Probabilities: uniformExcept(req.Questions["operation"].Criteria, "DONE"),
					},
				},
			}, nil
		}
		return &jev.SystemOneResponse{
			Model: "test",
			Answers: map[string]jev.Answer{
				"operation": {
					Type:          jev.QuestionChoice,
					Choice:        "DONE",
					Confidence:    1.0,
					Probabilities: uniformExcept(req.Questions["operation"].Criteria, "DONE"),
				},
			},
		}, nil
	})

	agent := jev.NewAgent(h, decisionClient, nil, jev.AgentConfig{SettleDelay: time.Millisecond})
	res, err := agent.Run(context.Background(), "Verify page", "")
	require.NoError(t, err)
	assert.Equal(t, "done", res.Status)
	assert.Equal(t, "https://example.test/next", res.FinalURL)
	require.Len(t, res.Steps, 2)
	assert.True(t, res.Steps[0].StaleRetry)
	assert.False(t, inputDispatched.Load())
}

func TestVercelDecisionsClientWireFormatAndRetries(t *testing.T) {
	var attempts atomic.Int32
	var capturedAuth string
	var capturedRaw map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAuth = r.Header.Get("Authorization")
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limited"}`))
			return
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedRaw))
		_ = json.NewEncoder(w).Encode(jev.VercelDecisionResponse{
			Model: "typesafe-ai/jev",
			Answers: []jev.VercelAnswer{
				{
					Type:       "choice",
					Name:       "operation",
					Choice:     "CLICK",
					Confidence: 0.97,
					Probabilities: []jev.VercelProbability{
						{Value: "CLICK", Probability: 0.97},
						{Value: "DONE", Probability: 0.03},
					},
				},
			},
			Usage: jev.Usage{InputTokens: 150, OutputTokens: 12},
		})
	}))
	defer srv.Close()

	client, err := jev.NewVercelDecisionsClient(jev.VercelConfig{
		APIKey:  "vercel-test-key",
		BaseURL: srv.URL + "/v1/decisions",
	})
	require.NoError(t, err)

	resp, err := client.Decide(context.Background(), jev.SystemOneRequest{
		State: map[string]any{"url": "https://example.com"},
		Questions: map[string]jev.Question{
			"operation": {
				Type:         jev.QuestionChoice,
				Instructions: "Pick operation",
				Criteria:     map[string]string{"CLICK": "Click button", "DONE": "Done"},
			},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, int32(2), attempts.Load(), "should retry 429 once and succeed")
	assert.Equal(t, "Bearer vercel-test-key", capturedAuth)

	// Vercel /v1/decisions strictly requires input to be a string, not a JSON object.
	_, isString := capturedRaw["input"].(string)
	assert.True(t, isString, "Vercel /v1/decisions input must be encoded as a string")
	assert.Equal(t, "typesafe-ai/jev", capturedRaw["model"])

	opAns := resp.Answers["operation"]
	assert.Equal(t, "CLICK", opAns.Choice)
	assert.InDelta(t, 0.97, opAns.Probabilities["CLICK"], 1e-6)
	assert.InDelta(t, 0.03, opAns.Probabilities["DONE"], 1e-6)
	require.NoError(t, jev.ValidateChoice(opAns, map[string]struct{}{"CLICK": {}, "DONE": {}}))
}

func TestNewDecisionClientAutoDetection(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "")
	t.Setenv("AI_GATEWAY_API_KEY", "vgw_test")
	t.Setenv("VERCEL_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "")

	c, err := jev.NewDecisionClient(jev.DecisionClientConfig{})
	require.NoError(t, err)
	_, isVercel := c.(*jev.VercelDecisionsClient)
	assert.True(t, isVercel)

	t.Setenv("TYPESAFE_API_KEY", "ts_test")
	c2, err := jev.NewDecisionClient(jev.DecisionClientConfig{})
	require.NoError(t, err)
	_, isSysOne := c2.(*jev.SystemOneClient)
	assert.True(t, isSysOne)
}

type decisionFunc func(ctx context.Context, req jev.SystemOneRequest) (*jev.SystemOneResponse, error)

func (f decisionFunc) Decide(ctx context.Context, req jev.SystemOneRequest) (*jev.SystemOneResponse, error) {
	return f(ctx, req)
}

type textGenFunc func(ctx context.Context, req jev.TextRequest) (*jev.TextResult, error)

func (f textGenFunc) GenerateText(ctx context.Context, req jev.TextRequest) (*jev.TextResult, error) {
	return f(ctx, req)
}

func uniformExcept(criteria map[string]string, chosen string) map[string]float64 {
	out := make(map[string]float64, len(criteria))
	for k := range criteria {
		if k == chosen {
			out[k] = 1.0
		} else {
			out[k] = 0.0
		}
	}
	return out
}
