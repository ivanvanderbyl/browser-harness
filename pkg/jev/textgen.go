package jev

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

const (
	DefaultTextModelBaseURL = "https://api.openai.com/v1"
	DefaultTextModel        = "gpt-4o-mini"
)

// TextRequest provides context for generating text only when Jev chooses TYPE_TEXT.
type TextRequest struct {
	Task        string
	PageURL     string
	PageTitle   string
	Control     Control
	ControlList string
	History     []HistoryEntry
}

// TextResult holds the generated string and whether Enter should be pressed afterwards.
type TextResult struct {
	Text       string `json:"text"`
	PressEnter bool   `json:"press_enter"`
}

// TextGenerator produces text payloads for TYPE_TEXT actions.
type TextGenerator interface {
	GenerateText(ctx context.Context, req TextRequest) (*TextResult, error)
}

// OpenAITextConfig configures OpenAITextGenerator.
type OpenAITextConfig struct {
	APIKey     string
	BaseURL    string
	Model      string
	HTTPClient *http.Client
}

// OpenAITextGenerator calls an OpenAI-compatible /chat/completions endpoint (including Vercel AI Gateway) in JSON mode.
type OpenAITextGenerator struct {
	apiKey     string
	endpoint   string
	model      string
	httpClient *http.Client
}

// NewOpenAITextGenerator creates a TextGenerator using TEXT_MODEL_* / OPENAI_API_KEY,
// falling back to AI_GATEWAY_API_KEY / VERCEL_API_KEY via Vercel AI Gateway.
func NewOpenAITextGenerator(cfg OpenAITextConfig) (*OpenAITextGenerator, error) {
	baseURL := firstNonEmpty(cfg.BaseURL, os.Getenv("TEXT_MODEL_BASE_URL"))
	apiKey := firstNonEmpty(cfg.APIKey, os.Getenv("TEXT_MODEL_API_KEY"), os.Getenv("OPENAI_API_KEY"))
	model := firstNonEmpty(cfg.Model, os.Getenv("TEXT_MODEL"))

	usedGatewayFallback := false
	if apiKey == "" {
		if gwKey := firstNonEmpty(os.Getenv("AI_GATEWAY_API_KEY"), os.Getenv("VERCEL_API_KEY")); gwKey != "" {
			apiKey = gwKey
			usedGatewayFallback = true
		}
	}
	if apiKey == "" {
		return nil, errors.New("TEXT_MODEL_API_KEY, OPENAI_API_KEY, or AI_GATEWAY_API_KEY is required when TYPE_TEXT is used")
	}

	if baseURL == "" {
		if usedGatewayFallback {
			baseURL = DefaultVercelChatBaseURL
		} else {
			baseURL = DefaultTextModelBaseURL
		}
	}
	endpoint := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}

	if model == "" {
		if strings.Contains(endpoint, "ai-gateway.vercel.sh") {
			model = DefaultVercelTextModel
		} else {
			model = DefaultTextModel
		}
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = defaultKeepAliveHTTPClient()
	}

	return &OpenAITextGenerator{
		apiKey:     apiKey,
		endpoint:   endpoint,
		model:      model,
		httpClient: httpClient,
	}, nil
}

// GenerateText requests strict JSON {"text": "...", "press_enter": bool} from the text model.
func (g *OpenAITextGenerator) GenerateText(ctx context.Context, req TextRequest) (*TextResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var hist strings.Builder
	for _, h := range req.History {
		fmt.Fprintf(&hist, "- step %d: %s", h.Step, h.Operation)
		if h.TargetLabel != "" {
			fmt.Fprintf(&hist, " on %q", h.TargetLabel)
		}
		if h.TypedText != "" {
			fmt.Fprintf(&hist, " typed=%q", h.TypedText)
		}
		hist.WriteByte('\n')
	}

	userPrompt := fmt.Sprintf(
		"Task: %s\nPage: %s (%s)\nTarget input [%d]: tag=%s type=%s label=%q placeholder=%q current_value=%q\nRecent history:\n%s\nVisible controls:\n%s\n\nReturn JSON object with exact keys {\"text\": string, \"press_enter\": boolean}.",
		req.Task,
		req.PageTitle,
		req.PageURL,
		req.Control.Index,
		req.Control.Tag,
		req.Control.Type,
		req.Control.Label,
		req.Control.Placeholder,
		req.Control.Value,
		hist.String(),
		req.ControlList,
	)

	payload := map[string]any{
		"model":       g.model,
		"temperature": 0,
		"response_format": map[string]string{
			"type": "json_object",
		},
		"messages": []map[string]string{
			{
				"role":    "system",
				"content": "You produce ONLY the exact string to type into a single web form input for a browser agent. Output strict JSON: {\"text\": \"...\", \"press_enter\": false}. Set press_enter=true only for search boxes or single-field inputs where submitting immediately makes sense.",
			},
			{
				"role":    "user",
				"content": userPrompt,
			},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, g.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+g.apiKey)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := g.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("textgen request: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("textgen %s returned HTTP %d: %s", g.endpoint, resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var completion struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &completion); err != nil {
		return nil, fmt.Errorf("decode textgen completion: %w", err)
	}
	if len(completion.Choices) == 0 {
		return nil, errors.New("textgen returned no choices: nothing typed")
	}

	return ParseStrictTextResult(completion.Choices[0].Message.Content)
}

// ParseStrictTextResult validates that the text model returned strict JSON with a non-null string text field and no unknown keys.
func ParseStrictTextResult(rawContent string) (*TextResult, error) {
	cleaned := cleanJSONFence(rawContent)
	if !strings.HasPrefix(cleaned, "{") || !strings.HasSuffix(cleaned, "}") {
		return nil, fmt.Errorf("invalid text helper output (nothing typed): expected JSON object, got %q", rawContent)
	}

	type rawTextPayload struct {
		Text       *string `json:"text"`
		PressEnter *bool   `json:"press_enter"`
	}

	dec := json.NewDecoder(strings.NewReader(cleaned))
	dec.DisallowUnknownFields()

	var parsed rawTextPayload
	if err := dec.Decode(&parsed); err != nil {
		return nil, fmt.Errorf("invalid text helper JSON (nothing typed): %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("invalid text helper JSON trailing data (nothing typed)")
	}
	if parsed.Text == nil {
		return nil, fmt.Errorf("invalid text helper output (nothing typed): text field must be a non-null string")
	}
	pressEnter := false
	if parsed.PressEnter != nil {
		pressEnter = *parsed.PressEnter
	}
	return &TextResult{
		Text:       *parsed.Text,
		PressEnter: pressEnter,
	}, nil
}

func cleanJSONFence(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx != -1 {
			s = s[idx+1:]
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	}
	return strings.TrimSpace(s)
}
