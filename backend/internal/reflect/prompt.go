// Package reflect turns a snapshot of the room (one camera frame plus what the tracker logged) into
// a structured summary and a request for the next track. It is one bounded model call per snapshot,
// not an agent: the steps never change, so nothing is left for a model to plan.
package reflect

import (
	"fmt"
	"strings"
)

// Snapshot is everything one reflection is given.
type Snapshot struct {
	Frame        []byte  // a JPEG still, or nil when the camera is off
	Window       int     // seconds the digest covers
	Digest       string  // the tracker's log, squeezed to a line per few seconds
	People       string  // who is tracked in the frame: id, position, activity
	Story        string  // the running story of the session so far
	Goal         string  // a preset name, the user's own sentence, or "" to follow the room
	Recent       []Heard // the last tracks played, oldest first
	Nudge        int     // the listener's own correction: above 0 asks for more energy, below 0 for less
	Genre        string  // the kind of music the listener asked for, in their words; "" leaves it open
	Personal     bool    // the listener asked for a song about this moment: lyrics may describe the scene
	Instrumental bool
}

// Heard is a track the room has already been played.
type Heard struct {
	Title string
	BPM   float64
	Key   string
	Style string
}

// Goals are the presets; any other text is passed through as the goal. The first four are the ones
// the app offers; the rest are kept for sets started before they were replaced.
var Goals = map[string]string{
	"focus": "Help me focus: settle into steady concentration and stay there. Even, unhurried grooves with no sudden " +
		"changes (heading for 70-90 BPM), soft drums, warm pads, nothing that asks for attention; few words or none.",
	"move": "Get me moving: build physical energy track by track. A driving pulse, a rising tempo (heading for " +
		"120-132 BPM), bright builds and a hook to move to.",
	"unwind": "Wind me down: slow the day to a stop. Lower the tempo track by track (heading for 60-80 BPM), fewer " +
		"drums, long soft sounds, space between notes; gentle words or none.",
	"lift": "Lift my mood: make it brighter, warmer and lighter. Major keys, bouncy grooves (heading for 100-118 BPM), " +
		"playful melodies, warm words about now and what is good.",
	"dance": "Make us dance: get people moving. Raise the energy track by track with a driving four-on-the-floor " +
		"pulse, a rising tempo (heading for 122-130 BPM), builds and drops, and a hook people can shout.",
	"sad": "Make us sad: bring the room down into something tender and melancholy. Slow the tempo track by track " +
		"(heading for 70-95 BPM), minor keys, space, fewer drums, lyrics about loss, distance and memory.",
	"happy": "Make us happy: lift the room. Major keys, bright chords, bouncy grooves (heading for 110-124 BPM), " +
		"warm and playful lyrics about now, together, light.",
	"horny": "Make us horny: turn the room sultry. Slow-burning grooves (heading for 92-112 BPM), deep bass, breathy " +
		"vocals, R&B-leaning house; lyrics flirtatious and suggestive about closeness and wanting, never explicit.",
}

// TempoRange is where each preset is heading, in BPM. The library's picker uses it too.
var TempoRange = map[string][2]float64{"focus": {70, 90}, "move": {120, 132}, "unwind": {60, 80}, "lift": {100, 118},
	"dance": {122, 130}, "sad": {70, 95}, "happy": {110, 124}, "horny": {92, 112}}

// Offered is the list of presets the app shows, in order.
var Offered = []string{"focus", "move", "unwind", "lift"}

const base = `You are the slow loop of a music assistant. A camera watches a space with people in it. It may be a
packed dance floor, a house party, a few friends, a couple at home, or one person. Do not assume it is a club.
%s Below is a digest of what a people-tracker logged over the last %d seconds,
the tracked people in the frame right now, and your running story of the session so far.

Rules:
- Describe the scene, never identify anyone. No names, ages, ethnicity, body descriptions or attractiveness.
- Only report what is visible. Write "unclear" instead of guessing, especially for drinks and small details.
- Motion is 0..1 (share of a body height travelled per second, scaled). The activity labels still / moving / dancing
  come from motion alone, so someone gesturing while they talk can be labelled "moving". Trust the frame over the label.
- With few people in view you can see more, so say more about each: posture, what they are doing, how they relate.

Tracker digest (oldest first):
%s

People tracked in this frame (id, position as x,y from 0..1 with 0,0 top-left, activity):
%s

Story so far: %s

%s

Reply with ONLY a JSON object, no code fence, in this shape:
{
 "setting": "crowd|party|small group|couple|solo|empty",
 "place": "what kind of space it looks like, in a few words (club, living room, kitchen, rooftop, ...)",
 "scene": "one sentence on the space right now",
 "people": [{"id": <tracker id or null if you cannot match>, "wearing": "...", "holding": "... or 'nothing visible' or 'unclear'", "doing": "..."}],
 "drinks": ["what people are drinking, or 'unclear'"],
 "dress": "overall style of dress in a few words",
 "interactions": ["up to 3 short notes on how people group and interact"],
 "mood": "two or three words",
 "energy": "low|medium|high",
 "trend": "rising|steady|falling",
 "phase": "for a dance floor: warm-up|build|peak|cool-down; otherwise a short label such as winding down, getting ready, deep in conversation",
 "themes": ["up to 3 short themes"],
 "story": "the story so far, updated, 2-3 sentences",
 "goal_progress": "far|approaching|there, or null when there is no goal",
 "move": "one sentence on how the next track pushes the room toward the goal and what changed from the last track, or null",
 "track": {
   "title": "short track title",
   "style": "comma-separated style tags: genre, tempo feel, instruments, mood",
   "description": "one paragraph telling a music generator what to make for where this space is heading next",
   "instrumental": %t,
   "lyrics": %s,
   "bpm": <integer>,
   "key": "for example A minor",
   "genre": "one or two words, for example lo-fi hip-hop",
   "energy": "low|medium|high: how energetic this track itself should be",
   "mood": "two or three words for this track itself"
 }
}
List at most 6 people. %s

%s Whatever the genre, fit it to the setting: a dance floor gets music a DJ can mix (a steady beat, a clean
16-bar intro and outro); a couple or a few friends talking, or one person working, get something that sits under
what they are doing, and quieter in feel the calmer the scene is.`

const anyGenre = `GENRE. Any kind of music is open to you: electronic, hip-hop, jazz, soul, rock, folk, pop, classical, ambient
and everything between. Choose what serves the goal and the scene, not what the last track was. Change genre between
tracks when a change would move the room, and say in "move" why you did; hold a genre when it is working.`

const askedGenre = `GENRE. The listener chose the kind of music: "%s". This is not a suggestion. The track must be that
kind of music: put it in "genre", and make it the first tag in "style". The goal and the scene decide the tempo, the
energy and the mood of the track within that genre; they never change the genre. Find variety inside it instead: a
different sub-style, different instruments, a different feel.
If what they wrote names an artist, a band or a song, do not repeat that name anywhere in your reply: music
generators refuse requests that name artists or songs. Describe that sound instead (its genre, era, instruments,
production and mood), use the description as the genre and style, and write wholly original lyrics and melody.`

const personalRule = `The listener has asked for a song about themselves and this moment, and has agreed to be
described. For the lyrics only, this replaces the rule above against describing people. When one person is in view,
that person is the listener: sing to them as "you" about how they look right now (hair, what they are wearing, their
expression, their posture), the mood that shows in their face and body, what they are doing, where they are and what
is around them. Be specific to what you can see, and be warm: observe, do not judge. Even so, never state or guess a
name, age, ethnicity, health or weight, do not rate how attractive anyone is, and say nothing unkind or sexual.
If more than one person is in view you cannot tell which is the listener, so describe the scene and what the group
is doing, and mention people only in general terms such as "you two" or "the room". Keep the title free of anything
that identifies a person. Use section tags on their own lines ([Intro], [Verse], [Chorus], [Outro]). At least 8 sung
lines and at most 20.`

const steer = `GOAL. You are not matching the room, you are steering it. The goal: %s
Judge from the frame and the digest how far the room is from that goal, then write the track that moves it one step
closer from where it is now. People follow a change they can feel but not one that jars: move the tempo 4 to 10 BPM
toward the goal per track, never more than 12, and change key only to the same key, its relative major or minor, or
a fifth away. If the last tracks have not moved the room (see the digest), change the approach, not just the tempo.
When the room has reached the goal, hold it there with variety instead of pushing further.`

const follow = `There is no goal: follow the room and write for where it is heading by itself.`

const vary = `VARIETY. The last tracks played to the room, oldest first (the last one is what is playing now):
%s
The next one must differ from each of them: a new title, a new lyrical theme and hook, a tempo at least 3 BPM away
from the last one, and at least two different style tags. Never write the same track twice.`

const lyricsRule = `Write lyrics for the track from the mood, themes and story of the room, never about a person you can
see: nothing about anyone's looks, clothes or what one individual is doing. Use section tags on their own
lines ([Intro], [Verse], [Chorus], [Drop], [Outro]). Keep them sparse, as electronic music does: a short hook that
repeats and at most two short verses. Always write lyrics, whatever the scene: never null, never empty, never tags
with no words under them. At least 6 sung lines and at most 16; a calm scene gets gentler words, not fewer than 6.`

// Prompt writes the instruction for one snapshot. frame says where the still is: "attached" for an
// engine that sends the image with the message, or a file path for one that reads it from disk.
func Prompt(s Snapshot, frame string) string {
	look := "The camera is off, so there is no frame: judge from the tracker digest alone and write \"unclear\" for anything it cannot tell you."
	if frame == "attached" {
		look = "Look at the attached still frame."
	} else if frame != "" {
		look = "Read the still frame at " + frame + "."
	}
	direction := follow
	if s.Goal != "" {
		goal := s.Goal
		if preset, ok := Goals[goal]; ok {
			goal = preset
		}
		direction = fmt.Sprintf(steer, goal)
	}
	if len(s.Recent) > 0 {
		lines := make([]string, len(s.Recent))
		for i, heard := range s.Recent {
			lines[i] = fmt.Sprintf(`- "%s", %.0f BPM, %s, %s`, heard.Title, heard.BPM, heard.Key, heard.Style)
		}
		direction += "\n\n" + fmt.Sprintf(vary, strings.Join(lines, "\n"))
	}
	if s.Nudge > 0 {
		direction += "\n\nThe listener has asked for more energy than the last track had: make the next one clearly more driving."
	} else if s.Nudge < 0 {
		direction += "\n\nThe listener has asked for less energy than the last track had: make the next one clearly calmer."
	}
	lyricsShape, rule := `"the lyrics, with \n between lines"`, lyricsRule
	instrumental := s.Instrumental && !s.Personal // a song about the moment needs words
	switch {
	case s.Personal:
		rule = personalRule
	case instrumental:
		lyricsShape, rule = "null", "The track is instrumental, with no vocals."
	}
	genre := anyGenre
	if strings.TrimSpace(s.Genre) != "" {
		genre = fmt.Sprintf(askedGenre, strings.ReplaceAll(strings.TrimSpace(s.Genre), `"`, "'"))
	}
	return fmt.Sprintf(base, look, s.Window, orNone(s.Digest, "(nothing logged yet)"), orNone(s.People, "(none)"),
		orNone(s.Story, "Nothing yet; this is the first look at the room."), direction, instrumental, lyricsShape, rule, genre)
}

func orNone(text, fallback string) string {
	if strings.TrimSpace(text) == "" {
		return fallback
	}
	return text
}
