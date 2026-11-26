package reflect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Engine is the one interface every inference backend sits behind: a snapshot in, a summary out.
// To add a backend, implement Engine in a new file and add it to Select.
type Engine interface {
	Name() string
	Reflect(ctx context.Context, snapshot Snapshot) (Summary, error)
}

// Summary is what the model saw and the track it asked for.
type Summary struct {
	Body    map[string]any // the JSON object described in the prompt
	CostUSD float64
	Took    time.Duration
}

type Settings struct {
	Choice   string // "openai", "cli" or "auto"
	BaseURL  string // an OpenAI-compatible endpoint, up to and including /v1
	APIKey   string
	Model    string
	PriceIn  float64 // dollars per million tokens, used only to report what a call cost
	PriceOut float64
}

// Select returns the configured engine. "auto" prefers the hosted endpoint when one is configured and
// falls back to the local `claude` command, which needs no key.
func Select(s Settings) (Engine, error) {
	var hosted, local Engine
	if engine := NewOpenAI(s); engine != nil {
		hosted = engine
	}
	if engine := NewCLI(); engine != nil {
		local = engine
	}
	switch s.Choice {
	case "openai":
		if hosted == nil {
			return nil, errors.New("INFERENCE=openai needs INFERENCE_BASE_URL and INFERENCE_MODEL")
		}
		return hosted, nil
	case "cli":
		if local == nil {
			return nil, errors.New("INFERENCE=cli needs the claude command installed")
		}
		return local, nil
	case "", "auto":
		if hosted != nil {
			return hosted, nil
		}
		return local, nil // may be nil: the server then runs without reflections
	}
	return nil, fmt.Errorf("unknown INFERENCE %q", s.Choice)
}

// parse reads the JSON object out of a model reply, tolerating a code fence or words around it.
func parse(reply string) (map[string]any, error) {
	from, to := strings.Index(reply, "{"), strings.LastIndex(reply, "}")
	if from < 0 || to < from {
		return nil, errors.New("the model's reply held no JSON object")
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(reply[from:to+1]), &body); err != nil {
		return nil, fmt.Errorf("the model's reply was not valid JSON: %w", err)
	}
	if _, ok := body["track"].(map[string]any); !ok {
		return nil, errors.New("the model's reply had no track request")
	}
	return body, nil
}
