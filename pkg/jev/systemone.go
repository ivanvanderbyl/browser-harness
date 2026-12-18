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
	"time"
)

const (
	DefaultSystemOneURL    = "https://api.typesafe.ai/v1/systemone"
	DefaultSystemOneModel  = "jev-latest"
	DefaultOpenRouterModel = "~typesafe/jev-latest"
)

// QuestionType defines a TypeSafe System One question kind.
type QuestionType string

const (
	QuestionChoice QuestionType = "choice"
	QuestionNoul   QuestionType = "noul"
	QuestionScore  QuestionType = "score"
	QuestionBox    QuestionType = "box"
)

// Question represents a single named question in a System One decision batch.
type Question struct {
	Type         QuestionType      `json:"type"`
	Instructions string            `json:"instructions,omitempty"`
	Criteria     map[string]string `json:"criteria,omitempty"`
	Options      []string          `json:"options,omitempty"`
}

// SystemOneRequest is the request payload for POST /v1/systemone.
type SystemOneRequest struct {
	Model     string              `json:"model"`
	State     any                 `json:"state"`
	Questions map[string]Question `json:"questions"`
}

// Answer represents a single answered question from System One.
type Answer struct {
	Type          QuestionType       `json:"type"`
	Choice        string             `json:"choice,omitempty"`
	Confidence    float64            `json:"confidence,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	Score         float64            `json:"score,omitempty"`
	YesProb       float64            `json:"yes_prob,omitempty"`
}

// Usage reports token usage for a System One decision call.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// SystemOneResponse is the JSON response from System One.
type SystemOneResponse struct {
	Model   string            `json:"model"`
	Answers map[string]Answer `json:"answers"`
	Usage   Usage             `json:"usage"`
}

// DecisionClient evaluates structured System One decision batches.
type DecisionClient interface {
	Decide(ctx context.Context, req SystemOneRequest) (*SystemOneResponse, error)
}

// DecisionClientConfig configures NewDecisionClient provider routing.
type DecisionClientConfig struct {
	Provider   string // "", "auto", "vercel", "typesafe", "openrouter"
	APIKey     string
	BaseURL    string
	Model      string
	HTTPClient *http.Client
}

// NewDecisionClient constructs either a Vercel AI Gateway client or a TypeSafe System One client.
func NewDecisionClient(cfg DecisionClientConfig) (DecisionClient, error) {
	provider := strings.ToLower(strings.TrimSpace(cfg.Provider))
	switch provider {
	case "vercel":
		return NewVercelDecisionsClient(VercelConfig{
			APIKey:     cfg.APIKey,
			BaseURL:    cfg.BaseURL,
			Model:      cfg.Model,
			HTTPClient: cfg.HTTPClient,
		})
	case "typesafe", "openrouter":
		return NewSystemOneClient(SystemOneConfig{
			APIKey:     cfg.APIKey,
			BaseURL:    cfg.BaseURL,
			Model:      cfg.Model,
			HTTPClient: cfg.HTTPClient,
		})
	case "", "auto":
		baseURL := strings.TrimSpace(cfg.BaseURL)
		if strings.Contains(baseURL, "ai-gateway.vercel.sh") {
			return NewVercelDecisionsClient(VercelConfig{
				APIKey:     cfg.APIKey,
				BaseURL:    cfg.BaseURL,
				Model:      cfg.Model,
				HTTPClient: cfg.HTTPClient,
			})
		}
		if baseURL != "" && (strings.Contains(baseURL, "typesafe.ai") || strings.Contains(baseURL, "openrouter.ai")) {
			return NewSystemOneClient(SystemOneConfig{
				APIKey:     cfg.APIKey,
				BaseURL:    cfg.BaseURL,
				Model:      cfg.Model,
				HTTPClient: cfg.HTTPClient,
			})
		}
		if strings.TrimSpace(os.Getenv("TYPESAFE_API_KEY")) != "" {
			return NewSystemOneClient(SystemOneConfig{
				APIKey:     cfg.APIKey,
				BaseURL:    cfg.BaseURL,
				Model:      cfg.Model,
				HTTPClient: cfg.HTTPClient,
			})
		}
		if strings.TrimSpace(os.Getenv("AI_GATEWAY_API_KEY")) != "" || strings.TrimSpace(os.Getenv("VERCEL_API_KEY")) != "" {
			return NewVercelDecisionsClient(VercelConfig{
				APIKey:     cfg.APIKey,
				BaseURL:    cfg.BaseURL,
				Model:      cfg.Model,
				HTTPClient: cfg.HTTPClient,
			})
		}
		if strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY")) != "" {
			return NewSystemOneClient(SystemOneConfig{
				APIKey:     cfg.APIKey,
				BaseURL:    cfg.BaseURL,
				Model:      cfg.Model,
				HTTPClient: cfg.HTTPClient,
			})
		}
		if strings.TrimSpace(cfg.APIKey) != "" {
			return NewSystemOneClient(SystemOneConfig{
				APIKey:     cfg.APIKey,
				BaseURL:    cfg.BaseURL,
				Model:      cfg.Model,
				HTTPClient: cfg.HTTPClient,
			})
		}
		return nil, errors.New("set AI_GATEWAY_API_KEY (or VERCEL_API_KEY) for Vercel AI Gateway or TYPESAFE_API_KEY for TypeSafe System One")
	default:
		return nil, fmt.Errorf("unsupported decision provider %q (expected auto, vercel, typesafe, or openrouter)", cfg.Provider)
	}
}

// SystemOneConfig configures SystemOneClient.
type SystemOneConfig struct {
	APIKey     string
	BaseURL    string
	Model      string
	HTTPClient *http.Client
}

// SystemOneClient is a stdlib HTTP/2 keep-alive client for TypeSafe AI's System One API.
type SystemOneClient struct {
	apiKey     string
	endpoint   string
	model      string
	httpClient *http.Client
}

// NewSystemOneClient constructs a SystemOneClient, falling back to TYPESAFE_* / OPENROUTER_API_KEY env vars.
func NewSystemOneClient(cfg SystemOneConfig) (*SystemOneClient, error) {
	endpoint := firstNonEmpty(
		cfg.BaseURL,
		os.Getenv("TYPESAFE_BASE_URL"),
		os.Getenv("TYPESAFE_API_URL"),
		DefaultSystemOneURL,
	)
	if !strings.HasSuffix(endpoint, "/systemone") && !strings.HasSuffix(endpoint, "/decisions") {
		endpoint = strings.TrimRight(endpoint, "/") + "/v1/systemone"
	}

	isOpenRouter := strings.Contains(endpoint, "openrouter.ai")

	apiKey := firstNonEmpty(cfg.APIKey, os.Getenv("TYPESAFE_API_KEY"))
	if apiKey == "" && isOpenRouter {
		apiKey = strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY"))
	}
	if apiKey == "" {
		return nil, errors.New("TYPESAFE_API_KEY is required for System One decisions")
	}

	model := firstNonEmpty(cfg.Model, os.Getenv("TYPESAFE_MODEL"))
	if model == "" {
		if isOpenRouter {
			model = DefaultOpenRouterModel
		} else {
			model = DefaultSystemOneModel
		}
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = defaultKeepAliveHTTPClient()
	}

	return &SystemOneClient{
		apiKey:     apiKey,
		endpoint:   endpoint,
		model:      model,
		httpClient: httpClient,
	}, nil
}

// Model returns the configured System One model identifier.
func (c *SystemOneClient) Model() string {
	return c.model
}

// Decide posts a SystemOneRequest and decodes the SystemOneResponse.
func (c *SystemOneClient) Decide(ctx context.Context, req SystemOneRequest) (*SystemOneResponse, error) {
	if req.Model == "" {
		req.Model = c.model
	}
	var out SystemOneResponse
	if err := postJSONWithRetry(ctx, c.httpClient, c.endpoint, c.apiKey, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func postJSONWithRetry(ctx context.Context, httpClient *http.Client, endpoint, apiKey string, reqBody, dst any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}

	var lastErr error
	for attempt := range 3 {
		if err := ctx.Err(); err != nil {
			return err
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return err
		}
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "application/json")

		resp, err := httpClient.Do(httpReq)
		if err != nil {
			return fmt.Errorf("decision request to %s failed: %w", endpoint, err)
		}
		respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("read decision response: %w", readErr)
		}

		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == 529) && attempt < 2 {
			lastErr = fmt.Errorf("model provider %s returned HTTP %d: %s", endpoint, resp.StatusCode, strings.TrimSpace(string(respBytes)))
			backoff := time.Duration(500*(1<<attempt)) * time.Millisecond
			select {
			case <-time.After(backoff):
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("model provider %s returned HTTP %d: %s", endpoint, resp.StatusCode, strings.TrimSpace(string(respBytes)))
		}
		if err := json.Unmarshal(respBytes, dst); err != nil {
			return fmt.Errorf("decode decision response from %s: %w", endpoint, err)
		}
		return nil
	}
	if lastErr != nil {
		return lastErr
	}
	return errors.New("model provider unavailable")
}
