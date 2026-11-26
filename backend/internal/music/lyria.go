package music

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

// Lyria is Google's song model on the Gemini API: one request in, one finished MP3 out, billed per song.
// Request and response shapes follow https://aistudio.google.com/docs/music-generation (read 2026-11-27).
type Lyria struct {
	key    string
	model  string
	client *http.Client
	url    string
}

func NewLyria(apiKey string) *Lyria {
	return &Lyria{key: apiKey, model: "lyria-3.5", client: &http.Client{Timeout: 10 * time.Minute},
		url: "https://generativelanguage.googleapis.com/v1beta/interactions"}
}

func (l *Lyria) Name() string { return "lyria" }

func (l *Lyria) Generate(ctx context.Context, request Request) (Track, error) {
	body, _ := json.Marshal(map[string]any{"model": l.model, "input": prompt(request)})
	call, err := http.NewRequestWithContext(ctx, http.MethodPost, l.url, bytes.NewReader(body))
	if err != nil {
		return Track{}, err
	}
	call.Header.Set("Content-Type", "application/json")
	call.Header.Set("Api-Revision", "2026-05-20")
	call.Header.Set("x-goog-api-key", l.key)
	response, err := l.client.Do(call)
	if err != nil {
		return Track{}, fmt.Errorf("lyria: %w", err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 200<<20))
	if err != nil {
		return Track{}, fmt.Errorf("lyria: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return Track{}, fmt.Errorf("lyria: HTTP %d: %s", response.StatusCode, snippet(raw))
	}

	var answer struct {
		ID    string `json:"id"`
		Steps []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
				Data string `json:"data"`
			} `json:"content"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return Track{}, fmt.Errorf("lyria: unreadable answer: %w", err)
	}
	track := Track{Extension: "mp3", SourceID: answer.ID}
	var words []string
	for _, step := range answer.Steps {
		if step.Type != "model_output" {
			continue
		}
		for _, part := range step.Content {
			switch part.Type {
			case "audio":
				if track.Audio, err = base64.StdEncoding.DecodeString(part.Data); err != nil {
					return Track{}, fmt.Errorf("lyria: audio was not base64: %w", err)
				}
			case "text":
				words = append(words, part.Text)
			}
		}
	}
	if len(track.Audio) == 0 {
		return Track{}, errors.New("lyria: the answer held no audio")
	}
	track.Lyrics = strings.Join(words, "\n")
	return track, nil
}

func snippet(raw []byte) string {
	text := strings.Join(strings.Fields(string(raw)), " ")
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}
