package harness

import (
	"context"
	"encoding/json"
	"fmt"

	cdpc "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/runtime"
)

// Eval evaluates expression in the active tab with awaitPromise=true and returnByValue=true.
func (h *Harness) Eval(ctx context.Context, expression string) (json.RawMessage, error) {
	sess, _, err := h.ActiveSession(ctx)
	if err != nil {
		return nil, err
	}
	awaitPromise := true
	returnByValue := true
	userGesture := true

	res, err := cdpc.Call(ctx, sess, runtime.Evaluate, runtime.EvaluateParams{
		Expression:    expression,
		AwaitPromise:  &awaitPromise,
		ReturnByValue: &returnByValue,
		UserGesture:   &userGesture,
	})
	if err != nil {
		return nil, fmt.Errorf("Runtime.evaluate: %w", err)
	}
	if res.ExceptionDetails != nil {
		return nil, formatJSException(res.ExceptionDetails)
	}
	if res.Result == nil || len(res.Result.Value) == 0 {
		return json.RawMessage("null"), nil
	}
	return json.RawMessage(res.Result.Value), nil
}

// EvalInto evaluates expression and unmarshals the JSON value into dst.
func (h *Harness) EvalInto(ctx context.Context, expression string, dst any) error {
	raw, err := h.Eval(ctx, expression)
	if err != nil {
		return err
	}
	if dst == nil {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("decode eval result: %w", err)
	}
	return nil
}

func formatJSException(ex *runtime.ExceptionDetails) error {
	if ex == nil {
		return nil
	}
	detail := ex.Text
	if ex.Exception != nil && ex.Exception.Description != "" {
		detail = ex.Exception.Description
	}
	if detail == "" {
		detail = "uncaught JS exception"
	}
	return fmt.Errorf("js exception (line %d, col %d): %s", ex.LineNumber, ex.ColumnNumber, detail)
}
