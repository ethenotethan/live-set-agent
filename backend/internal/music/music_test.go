package music

import (
	"strings"
	"testing"
)

func TestPromptAsksForTheFullLength(t *testing.T) {
	long := prompt(Request{Description: "warm and steady", Style: "hip hop", BPM: 84, Key: "D minor", Lyrics: "[Verse]\nla", Seconds: 240})
	for _, part := range []string{"Create a song 4 minutes and 0 seconds long", "[0:00 - 0:19] Intro", "[3:38 - 4:00] Outro", "Tempo: 84 BPM", "Lyrics (repeat the chorus", "[Verse]"} {
		if !strings.Contains(long, part) {
			t.Errorf("the prompt is missing %q:\n%s", part, long)
		}
	}
	// The sections tile the whole length with no gaps.
	lines := strings.Split(strings.TrimSpace(outline(240)), "\n")
	for i := 1; i < len(lines); i++ {
		ended := strings.TrimSuffix(strings.Fields(lines[i-1])[2], "]")
		if started := strings.TrimPrefix(strings.Fields(lines[i])[0], "["); started != ended {
			t.Errorf("section %d starts at %s but the one before ends at %s", i, started, ended)
		}
	}

	plain := prompt(Request{Description: "warm", Style: "ambient", Instrumental: true})
	if strings.Contains(plain, "minutes") || strings.Contains(plain, "Structure") || !strings.Contains(plain, "Instrumental, no vocals.") {
		t.Errorf("with no length asked for, the prompt should not mention one:\n%s", plain)
	}
}
