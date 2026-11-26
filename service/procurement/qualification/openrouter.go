package qualification

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
)

const ModelID = "openai/gpt-oss-20b"

//go:embed prompt.txt
var prompt string

const findingsSchema = `{
  "type":"object","additionalProperties":false,"required":["findings"],
  "properties":{"findings":{"type":"array","items":{
    "type":"object","additionalProperties":false,
    "required":["code","verdict","lot_id","stage","value","currency","evidence"],
    "properties":{
      "code":{"type":"string","enum":["software_subject","nmc_limit","simplified_submission","smb_open"]},
      "verdict":{"type":"string","enum":["yes","no","unknown"]},
      "lot_id":{"type":"string"},
      "stage":{"type":"string","enum":["submission","performance","unknown"]},
      "value":{"type":"string"},
      "currency":{"type":"string"},
      "evidence":{"type":"array","items":{"type":"object","additionalProperties":false,
        "required":["id","quote"],"properties":{"id":{"type":"string"},"quote":{"type":"string"}}}}
    }
  }}}
}`

type OpenRouter struct {
	client   *http.Client
	endpoint *url.URL
	token    string
	session  string
	mu       sync.Mutex
	first    chan struct{}
	warm     bool
}

func PipelineVersion() string {
	data := sha256.Sum256([]byte("rules-v2\x00" + ModelID + "\x00low\x00" + prompt + "\x00" + findingsSchema))
	return hex.EncodeToString(data[:])
}

func NewOpenRouter(client *http.Client, endpoint *url.URL, token, version string) *OpenRouter {
	hash := sha256.Sum256([]byte("ai-forge-procurement-qualification\x00" + version))
	return &OpenRouter{
		client: client, endpoint: endpoint.JoinPath("chat/completions"),
		token: token, session: hex.EncodeToString(hash[:]),
	}
}

func (c *OpenRouter) Assess(ctx context.Context, input ModelRequest) ([]ModelFinding, ModelUsage, error) {
	first, err := c.acquire(ctx)
	if err != nil {
		return nil, ModelUsage{}, err
	}
	result, usage, err := c.assess(ctx, input)
	if first {
		c.mu.Lock()
		c.warm = err == nil
		close(c.first)
		c.first = nil
		c.mu.Unlock()
	}
	return result, usage, err
}

func (c *OpenRouter) acquire(ctx context.Context) (bool, error) {
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		c.mu.Lock()
		first := c.first
		switch {
		case c.warm:
			c.mu.Unlock()
			return false, nil
		case first == nil:
			c.first = make(chan struct{})
			c.mu.Unlock()
			return true, nil
		default:
			c.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-first:
		}
	}
}

func (c *OpenRouter) assess(ctx context.Context, input ModelRequest) ([]ModelFinding, ModelUsage, error) {
	suffix, err := json.Marshal(input)
	if err != nil {
		return nil, ModelUsage{}, fmt.Errorf("encoding qualification input: %w", err)
	}
	payload, err := json.Marshal(map[string]any{
		"model": ModelID, "session_id": c.session, "max_tokens": 2800,
		"provider":  map[string]bool{"require_parameters": true},
		"reasoning": map[string]string{"effort": "low"},
		"messages": []map[string]string{
			{"role": "system", "content": prompt},
			{"role": "user", "content": string(suffix)},
		},
		"response_format": map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name": "procurement_findings", "strict": true, "schema": json.RawMessage(findingsSchema),
			},
		},
	})
	if err != nil {
		return nil, ModelUsage{}, fmt.Errorf("encoding model request: %w", err)
	}

	raw, err := c.complete(ctx, payload)
	if err != nil {
		return nil, ModelUsage{}, err
	}
	return decodeCompletion(raw)
}

func (c *OpenRouter) complete(ctx context.Context, payload []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint.String(), bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("creating OpenRouter request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	response, err := c.client.Do(req)
	if err != nil {
		return nil, errors.New("sending OpenRouter request")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OpenRouter returned HTTP %d", response.StatusCode)
	}
	return readResponse(response.Body, 1<<20)
}

func decodeCompletion(raw []byte) ([]ModelFinding, ModelUsage, error) {
	var envelope struct {
		ID       string `json:"id"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
		Usage    struct {
			ModelUsage

			PromptDetails struct {
				CachedTokens     *int64 `json:"cached_tokens"`
				CacheWriteTokens *int64 `json:"cache_write_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, ModelUsage{}, errors.New("decoding OpenRouter completion")
	}
	usage := envelope.Usage.ModelUsage
	usage.GenerationID, usage.Provider, usage.Model = envelope.ID, envelope.Provider, envelope.Model
	usage.CachedTokens, usage.CacheWriteTokens = envelope.Usage.PromptDetails.CachedTokens,
		envelope.Usage.PromptDetails.CacheWriteTokens
	if envelope.Model != ModelID {
		return nil, usage, errors.New("OpenRouter returned a different qualification model")
	}
	if len(envelope.Choices) != 1 || envelope.Choices[0].FinishReason != "stop" {
		return nil, usage, errors.New("OpenRouter did not finish a structured response")
	}
	var answer struct {
		Findings []ModelFinding `json:"findings"`
	}
	decoder := json.NewDecoder(bytes.NewBufferString(envelope.Choices[0].Message.Content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&answer); err != nil || answer.Findings == nil || len(answer.Findings) > 4 {
		return nil, usage, errors.New("invalid qualification response")
	}
	return answer.Findings, usage, nil
}
