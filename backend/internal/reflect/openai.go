package reflect

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// OpenAI sends the snapshot to any service that speaks the OpenAI chat-completions format, which most
// hosted and self-hosted model servers do. Nothing here is specific to one vendor: the address, the
// key and the model are settings, so changing provider is a configuration change.
type OpenAI struct {
	baseURL  string
	key      string
	model    string
	priceIn  float64 // dollars per million input tokens, for reporting cost; 0 when unknown
	priceOut float64
	client   *http.Client
}

// NewOpenAI returns nil unless both an address and a model are configured. A key is optional, since
// a model server on your own network may not want one.
func NewOpenAI(s Settings) *OpenAI {
	if s.BaseURL == "" || s.Model == "" {
		return nil
	}
	return &OpenAI{baseURL: strings.TrimRight(s.BaseURL, "/"), key: s.APIKey, model: s.Model,
		priceIn: s.PriceIn, priceOut: s.PriceOut, client: &http.Client{Timeout: 2 * time.Minute}}
}

func (o *OpenAI) Name() string { return "openai-compatible:" + o.model }

func (o *OpenAI) Reflect(ctx context.Context, snapshot Snapshot) (Summary, error) {
	started := time.Now()
	type part map[string]any
	var content []part
	frame := ""
	if len(snapshot.Frame) > 0 {
		frame = "attached"
		content = append(content, part{"type": "image_url",
			"image_url": part{"url": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(snapshot.Frame)}})
	}
	content = append(content, part{"type": "text", "text": Prompt(snapshot, frame)})
	body, _ := json.Marshal(map[string]any{
		"model":    o.model,
		"messages": []part{{"role": "user", "content": content}},
	})

	call, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Summary{}, err
	}
	call.Header.Set("Content-Type", "application/json")
	if o.key != "" {
		call.Header.Set("Authorization", "Bearer "+o.key)
	}
	response, err := o.client.Do(call)
	if err != nil {
		return Summary{}, fmt.Errorf("inference: %w", err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return Summary{}, fmt.Errorf("inference: %w", err)
	}
	switch {
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		return Summary{}, errors.New("inference: the endpoint rejected the API key")
	case response.StatusCode == http.StatusTooManyRequests:
		return Summary{}, errors.New("inference: the endpoint is rate-limiting this key; try again shortly")
	case response.StatusCode != http.StatusOK:
		return Summary{}, fmt.Errorf("inference: HTTP %d: %.300s", response.StatusCode, strings.Join(strings.Fields(string(raw)), " "))
	}

	var answer struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
				Refusal string `json:"refusal"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     float64 `json:"prompt_tokens"`
			CompletionTokens float64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil || len(answer.Choices) == 0 {
		return Summary{}, errors.New("inference: the endpoint's answer was not a chat completion")
	}
	message := answer.Choices[0].Message
	if message.Content == "" && message.Refusal != "" {
		return Summary{}, errors.New("inference: the model declined to describe this frame")
	}
	parsed, err := parse(message.Content)
	if err != nil {
		return Summary{}, err
	}
	cost := (answer.Usage.PromptTokens*o.priceIn + answer.Usage.CompletionTokens*o.priceOut) / 1e6
	return Summary{Body: parsed, CostUSD: cost, Took: time.Since(started)}, nil
}
