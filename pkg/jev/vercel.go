package jev

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	DefaultVercelDecisionsURL = "https://ai-gateway.vercel.sh/v1/decisions"
	DefaultVercelSystemOneURL = "https://ai-gateway.vercel.sh/typesafe/v1/systemone"
	DefaultVercelChatBaseURL  = "https://ai-gateway.vercel.sh/v1"
	DefaultVercelJevModel     = "typesafe-ai/jev"
	DefaultVercelTextModel    = "openai/gpt-4o-mini"
)

// VercelChoice represents a single choice option in POST /v1/decisions.
type VercelChoice struct {
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
}

// VercelQuestion represents a typed question in POST /v1/decisions.
type VercelQuestion struct {
	Type         string         `json:"type"`
	Name         string         `json:"name"`
	Instructions string         `json:"instructions,omitempty"`
	Choices      []VercelChoice `json:"choices,omitempty"`
}

// VercelDecisionRequest is the wire payload for Vercel AI Gateway's /v1/decisions endpoint.
type VercelDecisionRequest struct {
	Model     string           `json:"model"`
	Input     string           `json:"input"`
	Questions []VercelQuestion `json:"questions"`
}

// VercelProbability is a single probability entry returned by /v1/decisions.
type VercelProbability struct {
	Value       string  `json:"value"`
	Probability float64 `json:"probability"`
}

// VercelAnswer is a single answered question returned by /v1/decisions.
type VercelAnswer struct {
	Type          string              `json:"type"`
	Name          string              `json:"name"`
	Choice        string              `json:"choice,omitempty"`
	Confidence    float64             `json:"confidence,omitempty"`
	Probabilities []VercelProbability `json:"probabilities,omitempty"`
	Probability   float64             `json:"probability,omitempty"`
	Score         float64             `json:"score,omitempty"`
}

// VercelDecisionResponse is the response payload from POST /v1/decisions.
type VercelDecisionResponse struct {
	Model   string         `json:"model"`
	Answers []VercelAnswer `json:"answers"`
	Usage   Usage          `json:"usage"`
}

// VercelConfig configures VercelDecisionsClient.
type VercelConfig struct {
	APIKey     string
	BaseURL    string
	Model      string
	HTTPClient *http.Client
}

// VercelDecisionsClient calls Vercel AI Gateway's decision endpoints
// (https://ai-gateway.vercel.sh/v1/decisions or /typesafe/v1/systemone).
type VercelDecisionsClient struct {
	apiKey     string
	endpoint   string
	model      string
	systemOne  bool
	httpClient *http.Client
}

// NewVercelDecisionsClient creates a DecisionClient backed by Vercel AI Gateway.
func NewVercelDecisionsClient(cfg VercelConfig) (*VercelDecisionsClient, error) {
	endpoint := firstNonEmpty(
		cfg.BaseURL,
		os.Getenv("VERCEL_GATEWAY_URL"),
		os.Getenv("AI_GATEWAY_URL"),
		DefaultVercelDecisionsURL,
	)
	endpoint = strings.TrimRight(endpoint, "/")
	if strings.HasSuffix(endpoint, "/typesafe") {
		endpoint += "/v1/systemone"
	} else if endpoint == "https://ai-gateway.vercel.sh" || endpoint == "https://ai-gateway.vercel.sh/v1" {
		endpoint = "https://ai-gateway.vercel.sh/v1/decisions"
	}

	apiKey := firstNonEmpty(
		cfg.APIKey,
		os.Getenv("AI_GATEWAY_API_KEY"),
		os.Getenv("VERCEL_API_KEY"),
	)
	if apiKey == "" {
		return nil, errors.New("AI_GATEWAY_API_KEY or VERCEL_API_KEY is required for Vercel AI Gateway decisions")
	}

	model := firstNonEmpty(
		cfg.Model,
		os.Getenv("VERCEL_JEV_MODEL"),
		os.Getenv("TYPESAFE_MODEL"),
		DefaultVercelJevModel,
	)

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = defaultKeepAliveHTTPClient()
	}

	useSystemOne := strings.Contains(endpoint, "/typesafe/") || strings.HasSuffix(endpoint, "/systemone")
	return &VercelDecisionsClient{
		apiKey:     apiKey,
		endpoint:   endpoint,
		model:      model,
		systemOne:  useSystemOne,
		httpClient: httpClient,
	}, nil
}

// Model returns the configured Vercel AI Gateway model name.
func (c *VercelDecisionsClient) Model() string {
	return c.model
}

// Decide evaluates req against Vercel AI Gateway and returns a normalized SystemOneResponse.
func (c *VercelDecisionsClient) Decide(ctx context.Context, req SystemOneRequest) (*SystemOneResponse, error) {
	if req.Model == "" {
		req.Model = c.model
	}

	if c.systemOne {
		var out SystemOneResponse
		if err := postJSONWithRetry(ctx, c.httpClient, c.endpoint, c.apiKey, req, &out); err != nil {
			return nil, err
		}
		return &out, nil
	}

	vReq, err := toVercelDecisionRequest(req)
	if err != nil {
		return nil, err
	}
	var vResp VercelDecisionResponse
	if err := postJSONWithRetry(ctx, c.httpClient, c.endpoint, c.apiKey, vReq, &vResp); err != nil {
		return nil, err
	}
	return fromVercelDecisionResponse(vResp), nil
}

func toVercelDecisionRequest(req SystemOneRequest) (VercelDecisionRequest, error) {
	var inputStr string
	switch v := req.State.(type) {
	case string:
		inputStr = v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return VercelDecisionRequest{}, fmt.Errorf("encode state string for vercel decisions: %w", err)
		}
		inputStr = string(b)
	}

	qNames := make([]string, 0, len(req.Questions))
	for name := range req.Questions {
		qNames = append(qNames, name)
	}
	sort.Strings(qNames)

	questions := make([]VercelQuestion, 0, len(qNames))
	for _, name := range qNames {
		q := req.Questions[name]
		vq := VercelQuestion{
			Name:         name,
			Instructions: q.Instructions,
		}
		switch q.Type {
		case QuestionNoul:
			vq.Type = "predicate"
		case QuestionScore:
			vq.Type = "score"
		default:
			vq.Type = "choice"
			keys := make([]string, 0, len(q.Criteria))
			for k := range q.Criteria {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			choices := make([]VercelChoice, 0, len(keys))
			for _, k := range keys {
				choices = append(choices, VercelChoice{
					Value:       k,
					Description: q.Criteria[k],
				})
			}
			vq.Choices = choices
		}
		questions = append(questions, vq)
	}

	return VercelDecisionRequest{
		Model:     req.Model,
		Input:     inputStr,
		Questions: questions,
	}, nil
}

func fromVercelDecisionResponse(vResp VercelDecisionResponse) *SystemOneResponse {
	answers := make(map[string]Answer, len(vResp.Answers))
	for _, va := range vResp.Answers {
		ans := Answer{
			Choice:     va.Choice,
			Confidence: va.Confidence,
			Score:      va.Score,
			YesProb:    va.Probability,
		}
		switch va.Type {
		case "predicate", "boolean":
			ans.Type = QuestionNoul
		case "score":
			ans.Type = QuestionScore
		default:
			ans.Type = QuestionChoice
			if len(va.Probabilities) > 0 {
				probs := make(map[string]float64, len(va.Probabilities))
				for _, p := range va.Probabilities {
					probs[p.Value] = p.Probability
				}
				ans.Probabilities = probs
			}
		}
		answers[va.Name] = ans
	}
	return &SystemOneResponse{
		Model:   vResp.Model,
		Answers: answers,
		Usage:   vResp.Usage,
	}
}

func defaultKeepAliveHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 25 * time.Second,
		Transport: &http.Transport{
			ForceAttemptHTTP2:   true,
			MaxIdleConns:        32,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     90 * time.Second,
		},
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
