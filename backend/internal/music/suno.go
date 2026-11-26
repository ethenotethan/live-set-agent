package music

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

// SunoCLI reaches Suno through its MCP connector, driven by the local `claude` command that holds the
// user's Suno sign-in. It is for one person's own machine: it spends that person's Suno credits (about
// 10 per track plus 1 download credit), and Suno's terms do not allow offering it to other people.
type SunoCLI struct {
	model string
	run   func(ctx context.Context, prompt, tools string) (string, error)
}

// NewSunoCLI returns nil when the `claude` command is not installed.
func NewSunoCLI() *SunoCLI {
	if _, err := exec.LookPath("claude"); err != nil {
		return nil
	}
	s := &SunoCLI{model: "sonnet"}
	s.run = s.claude
	return s
}

func (s *SunoCLI) Name() string { return "suno-cli" }

const sunoCreate = `Call the mcp__suno__audio-create tool exactly once with exactly these arguments and no others:
%s
Then call mcp__suno__audio-wait once with every id from clip_ids in ` + "`ids`" + ` and until "complete"; if it still reports a
pending clip, call it again, at most 6 times. Never call audio-create a second time, even if something fails.
Reply with ONLY a JSON object, no code fence: {"id": "<the first clip id>", "error": null}
or {"id": null, "error": "<what it said>"} if audio-create failed.`

const sunoDownload = `Call the mcp__suno__audio-download tool with id "%s", format "mp3" and confirm true. The user has
approved spending one download credit on this song. If it answers ` + "`processing`" + `, call it again with the same
arguments, at most 4 more times. Reply with ONLY a JSON object, no code fence: {"url": "<the url>", "error": null},
or {"url": null, "error": "<what it said>"} if there is no url.`

func (s *SunoCLI) Generate(ctx context.Context, request Request) (Track, error) {
	style := request.Style
	if request.BPM > 0 {
		style += fmt.Sprintf(", %.0f BPM", request.BPM)
	}
	if request.Key != "" {
		style += ", " + request.Key
	}
	arguments := map[string]any{"title": request.Title, "style": style, "instrumental": request.Instrumental || request.Lyrics == "",
		"idempotency_key": "live-set-" + request.ID}
	if arguments["instrumental"] == false {
		arguments["lyrics"] = request.Lyrics
	}
	pretty, _ := json.MarshalIndent(arguments, "", "  ")

	var made struct{ ID, Error string }
	if err := s.ask(ctx, fmt.Sprintf(sunoCreate, pretty), "mcp__suno__audio-create,mcp__suno__audio-wait", &made); err != nil {
		return Track{}, err
	}
	if made.ID == "" {
		return Track{}, fmt.Errorf("suno: %s", orDefault(made.Error, "no song came back"))
	}
	var link struct{ URL, Error string }
	if err := s.ask(ctx, fmt.Sprintf(sunoDownload, made.ID), "mcp__suno__audio-download", &link); err != nil {
		return Track{}, err
	}
	if link.URL == "" {
		return Track{}, fmt.Errorf("suno: %s", orDefault(link.Error, "no download link came back"))
	}

	fetch, err := http.NewRequestWithContext(ctx, http.MethodGet, link.URL, nil)
	if err != nil {
		return Track{}, err
	}
	fetch.Header.Set("User-Agent", "Mozilla/5.0")
	response, err := (&http.Client{Timeout: 2 * time.Minute}).Do(fetch)
	if err != nil {
		return Track{}, fmt.Errorf("suno: download: %w", err)
	}
	defer response.Body.Close()
	audio, err := io.ReadAll(io.LimitReader(response.Body, 200<<20))
	if err != nil || response.StatusCode != http.StatusOK || len(audio) < 50_000 {
		return Track{}, fmt.Errorf("suno: download failed (HTTP %d, %d bytes)", response.StatusCode, len(audio))
	}
	return Track{Audio: audio, Extension: "mp3", SourceID: made.ID}, nil
}

// ask runs one prompt and reads the JSON object in the reply into out.
func (s *SunoCLI) ask(ctx context.Context, prompt, tools string, out any) error {
	text, err := s.run(ctx, prompt, tools)
	if err != nil {
		return fmt.Errorf("suno: %w", err)
	}
	from, to := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if from < 0 || to < from {
		return errors.New("suno: the reply held no JSON")
	}
	return json.Unmarshal([]byte(text[from:to+1]), out)
}

func (s *SunoCLI) claude(ctx context.Context, prompt, tools string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "claude", "-p", prompt, "--model", s.model, "--allowedTools", tools, "--output-format", "json").Output()
	if err != nil {
		return "", err
	}
	var reply struct{ Result string }
	if err := json.Unmarshal(out, &reply); err != nil {
		return "", err
	}
	return reply.Result, nil
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
