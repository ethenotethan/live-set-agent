// Package music is the one interface every music generator sits behind. The rest of the server asks
// for a track and gets back an audio file; which service made it is a setting.
//
// To add a generator: implement Provider in a new file and add it to Available.
package music

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Request is what the agent wants to hear next. Providers use what they support and ignore the rest.
type Request struct {
	Title        string
	Style        string  // comma-separated tags: genre, instruments, mood
	Description  string  // a paragraph for generators that take prose
	Lyrics       string  // with section tags on their own lines; empty for an instrumental
	BPM          float64 // a request, not a guarantee; the library measures what comes back
	Key          string
	Instrumental bool
	ID           string // stable per request, so a retry does not pay for a second track
}

// Track is a finished piece of audio.
type Track struct {
	Audio     []byte
	Extension string // "mp3" or "wav"
	Lyrics    string // what the generator sang, when it wrote or changed the lyrics itself
	SourceID  string // the provider's own id for the track, for support and debugging
}

type Provider interface {
	Name() string
	// Generate blocks until the track is ready, which can take minutes.
	Generate(ctx context.Context, request Request) (Track, error)
}

// ErrNoProvider means no generator is configured; the library then plays only what it already holds.
var ErrNoProvider = errors.New("no music provider is configured")

type Settings struct {
	Choice       string // a provider name, "none", or "auto" for the first one that is ready
	GeminiAPIKey string
}

// Available lists every provider that could run with these settings, in order of preference.
func Available(s Settings) []Provider {
	var ready []Provider
	if s.GeminiAPIKey != "" {
		ready = append(ready, NewLyria(s.GeminiAPIKey))
	}
	if suno := NewSunoCLI(); suno != nil {
		ready = append(ready, suno)
	}
	return ready
}

// Select returns the configured provider, or nil when the choice is "none" or nothing is ready.
func Select(s Settings) (Provider, error) {
	ready := Available(s)
	switch s.Choice {
	case "none":
		return nil, nil
	case "", "auto":
		if len(ready) == 0 {
			return nil, nil
		}
		return ready[0], nil
	}
	names := make([]string, 0, len(ready))
	for _, provider := range ready {
		if provider.Name() == s.Choice {
			return provider, nil
		}
		names = append(names, provider.Name())
	}
	return nil, fmt.Errorf("music provider %q is not available (ready: %s)", s.Choice, strings.Join(names, ", "))
}

// prompt writes a request as prose, for generators that take one text input.
func prompt(r Request) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s. Style: %s.", strings.TrimSpace(r.Description), r.Style)
	if r.BPM > 0 {
		fmt.Fprintf(&b, " Tempo: %.0f BPM.", r.BPM)
	}
	if r.Key != "" {
		fmt.Fprintf(&b, " Key: %s.", r.Key)
	}
	if r.Instrumental || r.Lyrics == "" {
		b.WriteString(" Instrumental, no vocals.")
	} else {
		fmt.Fprintf(&b, "\n\nLyrics:\n%s", r.Lyrics)
	}
	return b.String()
}
