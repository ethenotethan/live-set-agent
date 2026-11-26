package reflect

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// CLI runs the snapshot through the local `claude` command. It needs no API key, which makes it the
// way to run on one's own machine; it is slower and dearer per call than the hosted API.
type CLI struct{ model string }

// NewCLI returns nil when the `claude` command is not installed.
func NewCLI() *CLI {
	if _, err := exec.LookPath("claude"); err != nil {
		return nil
	}
	return &CLI{model: "sonnet"}
}

func (c *CLI) Name() string { return "cli" }

func (c *CLI) Reflect(ctx context.Context, snapshot Snapshot) (Summary, error) {
	started := time.Now()
	dir, err := os.MkdirTemp("", "reflect-")
	if err != nil {
		return Summary{}, err
	}
	defer os.RemoveAll(dir) // the frame is kept only for the length of the call
	frame := ""
	if len(snapshot.Frame) > 0 {
		frame = filepath.Join(dir, "frame.jpg")
		if err := os.WriteFile(frame, snapshot.Frame, 0o600); err != nil {
			return Summary{}, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "claude", "-p", Prompt(snapshot, frame), "--model", c.model,
		"--allowedTools", "Read", "--output-format", "json")
	command.Dir = dir
	out, err := command.Output()
	if err != nil {
		return Summary{}, err
	}
	var reply struct {
		Result  string  `json:"result"`
		CostUSD float64 `json:"total_cost_usd"`
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		return Summary{}, err
	}
	body, err := parse(reply.Result)
	if err != nil {
		return Summary{}, err
	}
	return Summary{Body: body, CostUSD: reply.CostUSD, Took: time.Since(started)}, nil
}
