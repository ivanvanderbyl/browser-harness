package jev

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/ivanvanderbyl/browser-harness/pkg/harness"
)

// AgentConfig configures Agent.Run behavior.
type AgentConfig struct {
	MaxSteps         int
	MaxStaleRetries  int
	LoopDetectWindow int
	SettleDelay      time.Duration
	OnStep           func(StepEvent)
}

// StepEvent captures rich telemetry and timings for a single Jev decision/execution step.
type StepEvent struct {
	Step          int                `json:"step"`
	URL           string             `json:"url"`
	Title         string             `json:"title"`
	ControlCount  int                `json:"controlCount"`
	Operation     Operation          `json:"operation"`
	TargetIndex   int                `json:"targetIndex,omitempty"`
	TargetLabel   string             `json:"targetLabel,omitempty"`
	TypedText     string             `json:"typedText,omitempty"`
	OpConfidence  float64            `json:"opConfidence,omitempty"`
	OpProbs       map[string]float64 `json:"opProbabilities,omitempty"`
	TargetProbs   map[string]float64 `json:"targetProbabilities,omitempty"`
	SnapshotMS    int64              `json:"snapshotMs"`
	DecideMS      int64              `json:"decideMs"`
	TextGenMS     int64              `json:"textGenMs,omitempty"`
	ExecuteMS     int64              `json:"executeMs"`
	TotalMS       int64              `json:"totalMs"`
	StaleRetry    bool               `json:"staleRetry,omitempty"`
	Error         string             `json:"error,omitempty"`
}

// RunResult summarizes the completed Jev agent execution.
type RunResult struct {
	Status        string        `json:"status"` // "done", "blocked", "max_steps"
	Reason        string        `json:"reason,omitempty"`
	FinalURL      string        `json:"finalUrl"`
	FinalTitle    string        `json:"finalTitle"`
	Steps         []StepEvent   `json:"steps"`
	TotalDuration time.Duration `json:"totalDuration"`
}

// Agent runs the ultrafast Observe -> Decide -> (Optional TextGen) -> Guarded Execute loop.
type Agent struct {
	harness  *harness.Harness
	decision DecisionClient
	textGen  TextGenerator
	cfg      AgentConfig
}

// NewAgent constructs a Jev Agent layered over harness.Harness.
func NewAgent(h *harness.Harness, decision DecisionClient, textGen TextGenerator, cfg AgentConfig) *Agent {
	if cfg.MaxSteps <= 0 {
		cfg.MaxSteps = 30
	}
	if cfg.MaxStaleRetries <= 0 {
		cfg.MaxStaleRetries = 2
	}
	if cfg.LoopDetectWindow <= 0 {
		cfg.LoopDetectWindow = 3
	}
	if cfg.SettleDelay <= 0 {
		cfg.SettleDelay = 200 * time.Millisecond
	}
	return &Agent{
		harness:  h,
		decision: decision,
		textGen:  textGen,
		cfg:      cfg,
	}
}

// Run executes task starting at startURL (if non-empty) until DONE, BLOCKED, or MaxSteps.
func (a *Agent) Run(ctx context.Context, task, startURL string) (*RunResult, error) {
	if a.decision == nil {
		return nil, errors.New("jev: DecisionClient is required")
	}
	if task == "" {
		return nil, errors.New("jev: task is required")
	}

	started := time.Now()
	if startURL != "" {
		if _, err := a.harness.Goto(ctx, startURL, true); err != nil {
			return nil, fmt.Errorf("navigate to start URL: %w", err)
		}
	}

	var (
		history     []HistoryEntry
		steps       []StepEvent
		sigCounts   = make(map[string]int)
		lastSnap    *DOMSnapshot
		staleStreak int
	)

	for stepNum := 1; stepNum <= a.cfg.MaxSteps; stepNum++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		stepStart := time.Now()
		ev := StepEvent{Step: stepNum}

		// 1. Observe (single atomic DOM snapshot, zero screenshots).
		snapStart := time.Now()
		snap, err := SnapshotDOM(ctx, a.harness)
		ev.SnapshotMS = time.Since(snapStart).Milliseconds()
		if err != nil {
			ev.Error = err.Error()
			ev.TotalMS = time.Since(stepStart).Milliseconds()
			a.emit(&steps, ev)
			return nil, err
		}
		lastSnap = snap
		ev.URL = snap.URL
		ev.Title = snap.Title
		ev.ControlCount = len(snap.Controls)

		// 2. Decide (single round-trip System One call).
		decideStart := time.Now()
		req := BuildDecisionRequest("", task, snap, history)
		resp, err := a.decision.Decide(ctx, req)
		ev.DecideMS = time.Since(decideStart).Milliseconds()
		if err != nil {
			ev.Error = err.Error()
			ev.TotalMS = time.Since(stepStart).Milliseconds()
			a.emit(&steps, ev)
			return nil, err
		}

		opAns := resp.Answers["operation"]
		op := ParseOperation(opAns.Choice)
		ev.Operation = op
		ev.OpConfidence = opAns.Confidence
		ev.OpProbs = opAns.Probabilities

		if op == OpDone {
			ev.TotalMS = time.Since(stepStart).Milliseconds()
			a.emit(&steps, ev)
			return &RunResult{
				Status:        "done",
				FinalURL:      snap.URL,
				FinalTitle:    snap.Title,
				Steps:         steps,
				TotalDuration: time.Since(started),
			}, nil
		}
		if op == OpBlocked {
			ev.TotalMS = time.Since(stepStart).Milliseconds()
			a.emit(&steps, ev)
			return &RunResult{
				Status:        "blocked",
				Reason:        "model selected BLOCKED",
				FinalURL:      snap.URL,
				FinalTitle:    snap.Title,
				Steps:         steps,
				TotalDuration: time.Since(started),
			}, nil
		}

		var (
			ctrl      *Control
			targetIdx int
		)
		if op.RequiresTarget() {
			tAns, ok := resp.Answers["target"]
			if !ok {
				ev.Error = "missing target answer"
				ev.TotalMS = time.Since(stepStart).Milliseconds()
				a.emit(&steps, ev)
				return &RunResult{
					Status:        "blocked",
					Reason:        "target index omitted by model",
					FinalURL:      snap.URL,
					FinalTitle:    snap.Title,
					Steps:         steps,
					TotalDuration: time.Since(started),
				}, nil
			}
			ev.TargetProbs = tAns.Probabilities
			idx, err := strconv.Atoi(tAns.Choice)
			if err != nil || idx < 0 || idx >= len(snap.Controls) {
				ev.Error = fmt.Sprintf("invalid target index %q", tAns.Choice)
				ev.TotalMS = time.Since(stepStart).Milliseconds()
				a.emit(&steps, ev)
				return &RunResult{
					Status:        "blocked",
					Reason:        ev.Error,
					FinalURL:      snap.URL,
					FinalTitle:    snap.Title,
					Steps:         steps,
					TotalDuration: time.Since(started),
				}, nil
			}
			targetIdx = idx
			ctrl = &snap.Controls[idx]
			ev.TargetIndex = idx
			ev.TargetLabel = FormatControlSummary(*ctrl)
		}

		// Loop detection across identical state + action.
		loopSig := fmt.Sprintf("%s|%s|%d", snap.Fingerprint, op, targetIdx)
		sigCounts[loopSig]++
		if sigCounts[loopSig] >= a.cfg.LoopDetectWindow {
			ev.TotalMS = time.Since(stepStart).Milliseconds()
			a.emit(&steps, ev)
			return &RunResult{
				Status:        "blocked",
				Reason:        fmt.Sprintf("stuck repeating %s on unchanged DOM", op),
				FinalURL:      snap.URL,
				FinalTitle:    snap.Title,
				Steps:         steps,
				TotalDuration: time.Since(started),
			}, nil
		}

		// 3. Optional TextGen ONLY for TYPE_TEXT (or option pick for SELECT).
		var textRes *TextResult
		if op == OpTypeText {
			if a.textGen == nil {
				return nil, errors.New("jev: TextGenerator is required for TYPE_TEXT")
			}
			tgStart := time.Now()
			tr, err := a.textGen.GenerateText(ctx, TextRequest{
				Task:        task,
				PageURL:     snap.URL,
				PageTitle:   snap.Title,
				Control:     *ctrl,
				ControlList: FormatControlTable(snap),
				History:     history,
			})
			ev.TextGenMS = time.Since(tgStart).Milliseconds()
			if err != nil {
				ev.Error = err.Error()
				ev.TotalMS = time.Since(stepStart).Milliseconds()
				a.emit(&steps, ev)
				return nil, err
			}
			textRes = tr
			ev.TypedText = tr.Text
		}

		optionIdx := 0
		if op == OpSelect && ctrl != nil && len(ctrl.Options) > 1 {
			selReq := BuildSelectOptionRequest("", task, *ctrl, snap)
			selResp, err := a.decision.Decide(ctx, selReq)
			if err != nil {
				return nil, err
			}
			if idx, err := strconv.Atoi(selResp.Answers["option"].Choice); err == nil {
				optionIdx = idx
			}
		}

		// 4. Guarded Execute.
		execStart := time.Now()
		err = executeAction(ctx, a.harness, snap, op, ctrl, textRes, optionIdx)
		ev.ExecuteMS = time.Since(execStart).Milliseconds()
		if errors.Is(err, ErrStaleElement) {
			staleStreak++
			ev.StaleRetry = true
			ev.Error = err.Error()
			ev.TotalMS = time.Since(stepStart).Milliseconds()
			a.emit(&steps, ev)
			if staleStreak > a.cfg.MaxStaleRetries {
				return &RunResult{
					Status:        "blocked",
					Reason:        "exceeded max stale element retries",
					FinalURL:      snap.URL,
					FinalTitle:    snap.Title,
					Steps:         steps,
					TotalDuration: time.Since(started),
				}, nil
			}
			continue
		}
		if err != nil {
			ev.Error = err.Error()
			ev.TotalMS = time.Since(stepStart).Milliseconds()
			a.emit(&steps, ev)
			return nil, err
		}
		staleStreak = 0

		history = append(history, HistoryEntry{
			Step:        stepNum,
			URL:         snap.URL,
			Operation:   op,
			TargetIndex: targetIdx,
			TargetLabel: ev.TargetLabel,
			TypedText:   ev.TypedText,
		})

		ev.TotalMS = time.Since(stepStart).Milliseconds()
		a.emit(&steps, ev)

		if op != OpWait && a.cfg.SettleDelay > 0 {
			select {
			case <-time.After(a.cfg.SettleDelay):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}

	finalURL, finalTitle := "", ""
	if lastSnap != nil {
		finalURL = lastSnap.URL
		finalTitle = lastSnap.Title
	}
	return &RunResult{
		Status:        "max_steps",
		Reason:        fmt.Sprintf("reached max steps (%d)", a.cfg.MaxSteps),
		FinalURL:      finalURL,
		FinalTitle:    finalTitle,
		Steps:         steps,
		TotalDuration: time.Since(started),
	}, nil
}

func (a *Agent) emit(steps *[]StepEvent, ev StepEvent) {
	*steps = append(*steps, ev)
	if a.cfg.OnStep != nil {
		a.cfg.OnStep(ev)
	}
}
