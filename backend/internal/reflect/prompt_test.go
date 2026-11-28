package reflect

import (
	"strings"
	"testing"
)

func TestPromptFollowsTheListenersChoices(t *testing.T) {
	has := func(prompt string, parts ...string) bool {
		for _, part := range parts {
			if !strings.Contains(prompt, part) {
				return false
			}
		}
		return true
	}

	open := Prompt(Snapshot{Frame: []byte{1}}, "attached")
	if strings.Contains(open, "always electronic") || !has(open, "Any kind of music is open to you", "jazz", `"genre":`) {
		t.Error("with no genre asked for, the prompt should leave the genre open and ask for one back")
	}
	if !has(open, "never about a person you can", `"instrumental": false`) {
		t.Error("ordinary lyrics must not be about anyone in view")
	}

	jazz := Prompt(Snapshot{Genre: `late-night "jazz"`}, "")
	if !has(jazz, `The listener chose the kind of music: "late-night 'jazz'"`, "never change the genre", "do not repeat that name") || strings.Contains(jazz, "Any kind of music is open") {
		t.Error("a genre the listener asked for should be passed on, with its quotes made safe")
	}

	quiet := Prompt(Snapshot{Instrumental: true}, "")
	if !has(quiet, `"instrumental": true`, `"lyrics": null`, "The track is instrumental") {
		t.Error("an instrumental request should ask for no lyrics")
	}

	// A song about the listener: it may describe them, it always has words, and the limits stay.
	personal := Prompt(Snapshot{Personal: true, Instrumental: true}, "attached")
	if !has(personal, "how they look right now", "has agreed to be", `"instrumental": false`) {
		t.Error("a personal song should describe the listener and have words even if instrumental was chosen")
	}
	if !has(personal, "name, age, ethnicity, health or weight", "nothing unkind or sexual", "more than one person is in view") {
		t.Error("a personal song keeps its limits: no guessing who or what someone is, nothing unkind, others only in general terms")
	}
	if strings.Contains(personal, "never about a person you can") {
		t.Error("the ordinary lyric rule should be replaced, not added to, for a personal song")
	}
}
