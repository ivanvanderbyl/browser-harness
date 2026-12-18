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
	endpoint := strings.TrimSpace(cfg.BaseURL)
	if endpoint == "" {
		endpoint = strings.TrimSpace(os.Getenv("TYPESAFE_BASE_URL"))
	}
	if endpoint == "" {
		endpoint = strings.TrimSpace(os.Getenv("TYPESAFE_API_URL"))
	}
	if endpoint == "" {
		endpoint = DefaultSystemOneURL
	}
	// Accept either a base host (https://api.typesafe.ai) or full endpoint path.
	if !strings.HasSuffix(endpoint, "/systemone") && !strings.HasSuffix(endpoint, "/decisions") {
		endpoint = strings.TrimRight(endpoint, "/") + "/v1/systemone"
	}

	isOpenRouter := strings.Contains(endpoint, "openrouter.ai")

	apiKey := strings.TrimSpace(cfg.APIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("TYPESAFE_API_KEY"))
	}
	if apiKey == "" && isOpenRouter {
		apiKey = strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY"))
	}
	if apiKey == "" {
		return nil, errors.New("TYPESAFE_API_KEY is required for System One decisions")
	}

	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = strings.TrimSpace(os.Getenv("TYPESAFE_MODEL"))
	}
	if model == "" {
		if isOpenRouter {
			model = DefaultOpenRouterModel
		} else {
			model = DefaultSystemOneModel
		}
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		transport := &http.Transport{
			ForceAttemptHTTP2:   true,
			MaxIdleConns:        32,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     90 * time.Second,
		}
		httpClient = &http.Client{
			Timeout:   20 * time.Second,
			Transport: transport,
		}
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
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal systemone request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("systemone request: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read systemone response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("systemone %s returned HTTP %d: %s", c.endpoint, resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var out SystemOneResponse
	if err := json.Unmarshal(respBytes, &out); err != nil {
		return nil, fmt.Errorf("decode systemone response: %w", err)
	}
	return &out, nil
}
