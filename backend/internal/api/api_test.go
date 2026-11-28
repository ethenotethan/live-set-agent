package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ethenotethan/live-set-agent/backend/internal/auth"
	"github.com/ethenotethan/live-set-agent/backend/internal/billing"
	"github.com/ethenotethan/live-set-agent/backend/internal/blob"
	"github.com/ethenotethan/live-set-agent/backend/internal/config"
	"github.com/ethenotethan/live-set-agent/backend/internal/db"
	"github.com/ethenotethan/live-set-agent/backend/internal/library"
	"github.com/ethenotethan/live-set-agent/backend/internal/music"
	"github.com/ethenotethan/live-set-agent/backend/internal/reflect"
	"github.com/ethenotethan/live-set-agent/backend/internal/secret"
)

// wav is a click track at the given tempo: enough for the library to measure.
func wav(bpm float64, seconds int) []byte {
	const rate = 22050
	samples := make([]int16, rate*seconds)
	for k := 0; float64(k)*60/bpm < float64(seconds-1); k++ {
		at := int(float64(k) * 60 / bpm * rate)
		for i := 0; i < rate/5; i++ {
			t := float64(i) / rate
			samples[at+i] += int16(20000 * math.Sin(2*math.Pi*(120*math.Exp(-t*30)+45)*t) * math.Exp(-t*14))
		}
	}
	var out bytes.Buffer
	out.WriteString("RIFF")
	binary.Write(&out, binary.LittleEndian, uint32(36+len(samples)*2))
	out.WriteString("WAVEfmt ")
	for _, field := range []any{uint32(16), uint16(1), uint16(1), uint32(rate), uint32(rate * 2), uint16(2), uint16(16)} {
		binary.Write(&out, binary.LittleEndian, field) // chunk size, PCM, mono, rate, bytes per second, block size, bits
	}
	out.WriteString("data")
	binary.Write(&out, binary.LittleEndian, uint32(len(samples)*2))
	binary.Write(&out, binary.LittleEndian, samples)
	return out.Bytes()
}

type fakeEngine struct {
	seen   []reflect.Snapshot
	energy string // what the next track is asked to be like, when a test sets it
	mood   string
}

func (f *fakeEngine) Name() string { return "fake" }
func (f *fakeEngine) Reflect(_ context.Context, s reflect.Snapshot) (reflect.Summary, error) {
	f.seen = append(f.seen, s)
	return reflect.Summary{CostUSD: 0.001, Took: time.Millisecond, Body: map[string]any{
		"scene": "Two people talking in a kitchen.", "story": "A quiet evening so far.", "energy": "low",
		"track": map[string]any{"title": "First Pulse", "style": "tech house", "description": "lift it", "bpm": 118.0,
			"key": "C minor", "lyrics": "[Verse]\nfeel it", "instrumental": false, "energy": f.energy, "mood": f.mood, "genre": "tech house"},
	}}, nil
}

type fakeProvider struct {
	mu    sync.Mutex
	asked []music.Request
	hold  chan struct{} // when set, the first request waits here, like a server that has stalled
}

func (f *fakeProvider) Name() string { return "fake" }
func (f *fakeProvider) Generate(ctx context.Context, r music.Request) (music.Track, error) {
	f.mu.Lock()
	f.asked = append(f.asked, r)
	first := len(f.asked) == 1
	f.mu.Unlock()
	if f.hold != nil && first {
		<-f.hold
	}
	return music.Track{Audio: wav(120, 20), Extension: "wav", SourceID: "x"}, nil
}

func (f *fakeProvider) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.asked)
}

// work runs a server's generation workers for the length of the test.
func (h *harness) work(server *Server) {
	working, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); server.Work(working, 1, 20*time.Millisecond, time.Second) }()
	h.t.Cleanup(func() { stop(); <-done })
}

// another starts a second server on the same database, storage and providers, as a second machine
// would be, and returns a harness whose calls go to it.
func (h *harness) another(workers bool) *harness {
	first := h.api
	second := &Server{Cfg: first.Cfg, DB: first.DB, Box: first.Box, Auth: first.Auth, Engine: first.Engine,
		Provider: first.Provider, Library: first.Library, Billing: first.Billing}
	other := &harness{t: h.t, api: second, db: h.db, engine: h.engine, music: h.music}
	other.server = httptest.NewServer(second.Handler())
	h.t.Cleanup(other.server.Close)
	if workers {
		h.work(second)
	}
	return other
}

type harness struct {
	t      *testing.T
	api    *Server
	server *httptest.Server
	db     *db.DB
	engine *fakeEngine
	music  *fakeProvider
}

func start(t *testing.T, payments *billing.Client) *harness {
	url, stop, err := db.StartEmbedded(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop() })
	ctx := context.Background()
	database, err := db.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := db.Up(url); err != nil {
		t.Fatal(err)
	}
	box, _ := secret.New(bytes.Repeat([]byte{7}, 32))
	files, _ := blob.Open(blob.Settings{Dir: t.TempDir()})
	tracks := library.New(files)
	cfg := config.Config{PublicURL: "http://test", DevLogin: true, ReflectLimit: 3, GenerateLimit: 1, StaticDir: t.TempDir()}
	h := &harness{t: t, db: database, engine: &fakeEngine{}, music: &fakeProvider{}}
	h.api = &Server{Cfg: cfg, DB: database, Box: box, Auth: auth.New(cfg, database, box),
		Engine: h.engine, Provider: h.music, Library: tracks, Billing: payments}
	h.server = httptest.NewServer(h.api.Handler())
	t.Cleanup(h.server.Close)
	h.work(h.api)
	return h
}

// user creates a user with a live session and returns the user's id and session cookie.
func (h *harness) user(name string) (string, *http.Cookie) {
	var id string
	if err := h.db.Pool.QueryRow(context.Background(), `insert into users (subject) values ($1) returning id::text`, "test:"+name).Scan(&id); err != nil {
		h.t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("token-" + name))
	if _, err := h.db.Pool.Exec(context.Background(), `insert into auth_sessions (token_hash, user_id, expires_at) values ($1, $2::uuid, now() + interval '1 hour')`, sum[:], id); err != nil {
		h.t.Fatal(err)
	}
	return id, &http.Cookie{Name: "lsa_session", Value: "token-" + name}
}

func (h *harness) call(cookie *http.Cookie, method, path string, body any) (int, map[string]any) {
	var reader *bytes.Reader
	switch b := body.(type) {
	case nil:
		reader = bytes.NewReader(nil)
	case *bytes.Buffer:
		reader = bytes.NewReader(b.Bytes())
	default:
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	request, _ := http.NewRequest(method, h.server.URL+path, reader)
	if cookie != nil {
		request.AddCookie(cookie)
	}
	if form, ok := body.(*bytes.Buffer); ok {
		request.Header.Set("Content-Type", formType)
		_ = form
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		h.t.Fatal(err)
	}
	defer response.Body.Close()
	var out map[string]any
	json.NewDecoder(response.Body).Decode(&out)
	return response.StatusCode, out
}

var formType string

func TestSetsAreIsolatedEncryptedAndPlayTracks(t *testing.T) {
	if _, err := os.Stat("/dev/null"); err != nil {
		t.Skip()
	}
	h := start(t, nil)
	ctx := context.Background()
	alice, aliceCookie := h.user("alice")
	bob, bobCookie := h.user("bob")

	// Signed out, nothing is reachable.
	if status, _ := h.call(nil, "GET", "/api/sets/current", nil); status != 401 {
		t.Fatalf("signed out: got %d", status)
	}

	// Alice starts a set with a goal in her own words.
	status, started := h.call(aliceCookie, "POST", "/api/sets", map[string]string{"goal": "make us nostalgic for summer"})
	if status != 201 || started["goal"] != "make us nostalgic for summer" {
		t.Fatalf("start set: %d %v", status, started)
	}
	setID := started["id"].(string)

	// Encryption at rest: the goal is not readable in the table itself.
	var stored []byte
	h.db.Pool.QueryRow(ctx, `select goal_enc from sets where id = $1::uuid`, setID).Scan(&stored)
	if len(stored) == 0 || bytes.Contains(stored, []byte("nostalgic")) {
		t.Fatalf("goal is stored in the clear: %q", stored)
	}

	// Bob cannot see, change, or reflect on Alice's set.
	if _, current := h.call(bobCookie, "GET", "/api/sets/current", nil); current["set"] != nil {
		t.Fatalf("bob sees a set: %v", current)
	}
	if status, _ := h.call(bobCookie, "PATCH", "/api/sets/"+setID, map[string]string{"goal": "mine now"}); status != 404 {
		t.Fatalf("bob changed alice's set: %d", status)
	}
	if status, _ := h.call(bobCookie, "POST", "/api/sets/"+setID+"/reflections", map[string]any{"digest": "x"}); status != 404 {
		t.Fatalf("bob reflected on alice's set: %d", status)
	}

	// The same holds in the database itself, whatever the handlers do.
	count := func(user, table string) (n int) {
		if err := h.db.WithUser(ctx, user, func(tx pgx.Tx) error { return tx.QueryRow(ctx, `select count(*) from `+table).Scan(&n) }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count(alice, "sets") != 1 || count(bob, "sets") != 0 || count(bob, "users") != 1 {
		t.Fatalf("row-level security: alice sees %d sets, bob sees %d sets and %d users", count(alice, "sets"), count(bob, "sets"), count(bob, "users"))
	}
	if err := h.db.WithUser(ctx, bob, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into sets (user_id) values ($1::uuid)`, alice)
		return err
	}); err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("bob inserted a set as alice: %v", err)
	}
	if err := h.db.WithUser(ctx, bob, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select * from auth_sessions`)
		return err
	}); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("a signed-in user can read sessions: %v", err)
	}

	// With an empty library and no reflection yet, there is nothing to play.
	if status, need := h.call(aliceCookie, "POST", "/api/sets/"+setID+"/next", nil); status != 409 || need["need"] != "reflection" {
		t.Fatalf("next before a reflection: %d %v", status, need)
	}

	// A reflection is stored encrypted, carries the goal to the engine, and updates the story.
	status, reflection := h.call(aliceCookie, "POST", "/api/sets/"+setID+"/reflections", map[string]any{"digest": "people 2, motion 0.1", "window": 45})
	if status != 201 || reflection["scene"] != "Two people talking in a kitchen." {
		t.Fatalf("reflect: %d %v", status, reflection)
	}
	if h.engine.seen[0].Goal != "make us nostalgic for summer" || h.engine.seen[0].Digest != "people 2, motion 0.1" {
		t.Fatalf("engine saw %+v", h.engine.seen[0])
	}
	h.db.Pool.QueryRow(ctx, `select body_enc from reflections where set_id = $1::uuid`, setID).Scan(&stored)
	if bytes.Contains(stored, []byte("kitchen")) {
		t.Fatal("the reflection is stored in the clear")
	}
	if _, current := h.call(aliceCookie, "GET", "/api/sets/current", nil); current["set"].(map[string]any)["story"] != "A quiet evening so far." {
		t.Fatalf("story not kept: %v", current["set"])
	}

	// Next now has the provider make the track; the client asks again until it is ready.
	status, pending := h.call(aliceCookie, "POST", "/api/sets/"+setID+"/next", nil)
	if status != 202 || pending["title"] != "First Pulse" {
		t.Fatalf("next: %d %v", status, pending)
	}
	var track map[string]any
	for i := 0; i < 100 && track == nil; i++ {
		time.Sleep(100 * time.Millisecond)
		if status, got := h.call(aliceCookie, "POST", "/api/sets/"+setID+"/next", nil); status == 200 {
			track = got["track"].(map[string]any)
		}
	}
	if track == nil || math.Abs(track["bpm"].(float64)-120) > 0.1 || track["source"] != "fake" {
		t.Fatalf("generated track: %v", track)
	}
	if h.music.asked[0].BPM != 118 || h.music.asked[0].Lyrics == "" {
		t.Fatalf("provider was asked for %+v", h.music.asked[0])
	}
	if track["goal"] != "" {
		t.Fatalf("a typed goal became a tag on a shared track: %v", track["goal"])
	}
	trackID := track["id"].(string)

	// The audio is served, and Bob can hear the shared library too.
	for _, cookie := range []*http.Cookie{aliceCookie, bobCookie} {
		request, _ := http.NewRequest("GET", h.server.URL+"/api/tracks/"+trackID+"/audio", nil)
		request.AddCookie(cookie)
		response, _ := http.DefaultClient.Do(request)
		if response.StatusCode != 200 {
			t.Fatalf("audio: %d", response.StatusCode)
		}
		response.Body.Close()
	}

	// Once played, it is not offered again, and the set's one generation is spent.
	if status, _ := h.call(aliceCookie, "POST", "/api/sets/"+setID+"/plays", map[string]string{"track_id": trackID}); status != 204 {
		t.Fatalf("played: %d", status)
	}
	h.call(aliceCookie, "POST", "/api/sets/"+setID+"/reflections", map[string]any{"digest": "y"})
	if h.engine.seen[1].Recent[0].Title != "First Pulse" {
		t.Fatalf("the engine was not told what played: %+v", h.engine.seen[1].Recent)
	}
	if status, need := h.call(aliceCookie, "POST", "/api/sets/"+setID+"/next", map[string]float64{"playing_bpm": 120}); status != 409 || need["need"] != "limit" {
		t.Fatalf("next past the limit: %d %v", status, need)
	}

	// An uploaded track near the playing tempo is picked from the library, with no provider call.
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	part, _ := writer.CreateFormFile("file", "Slow Burn.wav")
	part.Write(wav(124, 20))
	writer.Close()
	formType = writer.FormDataContentType()
	if status, uploaded := h.call(aliceCookie, "POST", "/api/tracks", &form); status != 201 || math.Abs(uploaded["bpm"].(float64)-124) > 0.1 {
		t.Fatalf("upload: %d %v", status, uploaded)
	}
	status, picked := h.call(aliceCookie, "POST", "/api/sets/"+setID+"/next", map[string]float64{"playing_bpm": 120})
	if status != 200 || picked["from"] != "library" || picked["track"].(map[string]any)["title"] != "Slow Burn" {
		t.Fatalf("pick from library: %d %v", status, picked)
	}
	if len(h.music.asked) != 1 {
		t.Fatalf("the provider was called %d times", len(h.music.asked))
	}

	// Reflections stop at the set's limit.
	h.call(aliceCookie, "POST", "/api/sets/"+setID+"/reflections", map[string]any{"digest": "z"})
	if status, _ := h.call(aliceCookie, "POST", "/api/sets/"+setID+"/reflections", map[string]any{"digest": "z"}); status != 429 {
		t.Fatalf("reflection past the limit: %d", status)
	}

	// "Not for me" on a track: it is recorded, and that listener is never offered the track again,
	// in this set or a new one. Bob, who said nothing about it, still is.
	slowBurn := picked["track"].(map[string]any)["id"].(string)
	if status, _ := h.call(aliceCookie, "POST", "/api/sets/"+setID+"/feedback", map[string]any{"track_id": slowBurn, "liked": false}); status != 404 {
		t.Fatalf("feedback on a track that has not played: %d", status)
	}
	h.call(aliceCookie, "POST", "/api/sets/"+setID+"/plays", map[string]string{"track_id": slowBurn})
	if status, _ := h.call(aliceCookie, "POST", "/api/sets/"+setID+"/feedback", map[string]any{"track_id": slowBurn, "liked": false}); status != 204 {
		t.Fatalf("feedback: %d", status)
	}
	if status, _ := h.call(bobCookie, "POST", "/api/sets/"+setID+"/feedback", map[string]any{"track_id": slowBurn, "liked": true}); status != 404 {
		t.Fatalf("bob gave feedback on alice's set: %d", status)
	}
	_, fresh := h.call(aliceCookie, "POST", "/api/sets", map[string]string{"goal": ""})
	if status, again := h.call(aliceCookie, "POST", "/api/sets/"+fresh["id"].(string)+"/next", map[string]float64{"playing_bpm": 130}); status == 200 && again["track"].(map[string]any)["id"] == slowBurn {
		t.Fatal("alice was offered a track she marked not for me")
	}
	_, bobSet := h.call(bobCookie, "POST", "/api/sets", map[string]string{"goal": ""})
	if status, offered := h.call(bobCookie, "POST", "/api/sets/"+bobSet["id"].(string)+"/next", map[string]float64{"playing_bpm": 130}); status != 200 || offered["track"].(map[string]any)["id"] != slowBurn {
		t.Fatalf("alice's dislike hid the track from bob: %d %v", status, offered)
	}

	// The energy nudge moves the tempo the picker aims for.
	if got := library.Wanted("", 120); got != 120 {
		t.Fatalf("Wanted with no goal: %v", got)
	}

	// The account page's numbers, and the export, hold only the asker's own data, decrypted.
	_, stats := h.call(aliceCookie, "GET", "/api/account", nil)
	if stats["sessions"].(float64) != 2 || stats["tracks"].(float64) != 2 || stats["top_goal"] == nil {
		t.Fatalf("account stats: %v", stats)
	}
	_, export := h.call(aliceCookie, "GET", "/api/account/export", nil)
	sessions := export["sessions"].([]any)
	first := sessions[0].(map[string]any)
	if len(sessions) != 2 || first["goal"] != "make us nostalgic for summer" || len(first["reflections"].([]any)) != 3 ||
		first["reflections"].([]any)[0].(map[string]any)["scene"] != "Two people talking in a kitchen." || len(first["plays"].([]any)) != 2 {
		t.Fatalf("export: %d sessions, first %v", len(sessions), first)
	}
	if _, bobExport := h.call(bobCookie, "GET", "/api/account/export", nil); len(bobExport["sessions"].([]any)) != 1 {
		t.Fatalf("bob's export holds %d sessions", len(bobExport["sessions"].([]any)))
	}

	// A page on another site cannot make a signed-in browser change anything.
	request, _ := http.NewRequest("POST", h.server.URL+"/api/sets", strings.NewReader(`{}`))
	request.AddCookie(aliceCookie)
	request.Header.Set("Origin", "https://evil.example")
	response, _ := http.DefaultClient.Do(request)
	if response.StatusCode != 403 {
		t.Fatalf("cross-site request: %d", response.StatusCode)
	}

	// Deleting the account removes everything of Alice's and signs her out; Bob and the shared
	// library are untouched.
	if status, _ := h.call(aliceCookie, "DELETE", "/api/account", nil); status != 204 {
		t.Fatalf("delete account: %d", status)
	}
	if status, _ := h.call(aliceCookie, "GET", "/api/me", nil); status != 401 {
		t.Fatalf("still signed in after deleting the account: %d", status)
	}
	var left [5]int
	h.db.Pool.QueryRow(ctx, `select (select count(*) from users where id = $1::uuid), (select count(*) from sets where user_id = $1::uuid),
		(select count(*) from reflections where user_id = $1::uuid), (select count(*) from plays where user_id = $1::uuid),
		(select count(*) from auth_sessions where user_id = $1::uuid)`, alice).Scan(&left[0], &left[1], &left[2], &left[3], &left[4])
	if left != [5]int{} {
		t.Fatalf("rows left after deleting the account (user, sets, reflections, plays, sessions): %v", left)
	}
	var others, tracksLeft int
	h.db.Pool.QueryRow(ctx, `select (select count(*) from users where id = $1::uuid), (select count(*) from tracks)`, bob).Scan(&others, &tracksLeft)
	if others != 1 || tracksLeft != 2 {
		t.Fatalf("deleting alice touched bob (%d) or the library (%d tracks)", others, tracksLeft)
	}
}

func TestWantedTempoStepsTowardTheGoal(t *testing.T) {
	cases := []struct {
		goal    string
		playing float64
		want    float64
	}{
		{"dance", 100, 106}, {"dance", 120, 126}, {"dance", 126, 126}, {"sad", 120, 114}, {"sad", 0, 82.5},
		{"", 118, 118}, {"make us nostalgic", 0, 0},
	}
	for _, c := range cases {
		if got := library.Wanted(c.goal, c.playing); got != c.want {
			t.Errorf("Wanted(%q, %v) = %v, want %v", c.goal, c.playing, got, c.want)
		}
	}
}

// upload adds a click track to the library with the given labels and returns its id.
func (h *harness) upload(cookie *http.Cookie, title string, fields map[string]string) string {
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	part, _ := writer.CreateFormFile("file", title+".wav")
	part.Write(wav(120, 12))
	writer.WriteField("title", title)
	for key, value := range fields {
		writer.WriteField(key, value)
	}
	writer.Close()
	formType = writer.FormDataContentType()
	status, track := h.call(cookie, "POST", "/api/tracks", &form)
	if status != 201 {
		h.t.Fatalf("upload %s: %d %v", title, status, track)
	}
	return track["id"].(string)
}

func TestTheNextTrackMatchesVocalsEnergyAndMood(t *testing.T) {
	h := start(t, nil)
	_, cookie := h.user("alice")
	sung := h.upload(cookie, "Sung", map[string]string{"energy": "high", "mood": "bright euphoric", "instrumental": "false"})
	calm := h.upload(cookie, "Calm", map[string]string{"energy": "low", "mood": "calm warm", "instrumental": "true"})
	driving := h.upload(cookie, "Driving", map[string]string{"energy": "high", "mood": "driving dark", "instrumental": "true"})

	// The labels are stored and returned.
	_, list := h.call(cookie, "GET", "/api/tracks", nil)
	labels := map[string]map[string]any{}
	for _, item := range list["tracks"].([]any) {
		labels[item.(map[string]any)["title"].(string)] = item.(map[string]any)
	}
	if labels["Calm"]["energy"] != "low" || labels["Calm"]["mood"] != "calm warm" || labels["Calm"]["instrumental"] != true || labels["Sung"]["instrumental"] != false {
		t.Fatalf("stored labels: %v", labels)
	}

	next := func(body map[string]any) (int, string) {
		_, set := h.call(cookie, "POST", "/api/sets", map[string]string{"goal": ""})
		id := set["id"].(string)
		if h.engine.energy != "" {
			h.call(cookie, "POST", "/api/sets/"+id+"/reflections", map[string]any{"digest": "x"})
		}
		status, got := h.call(cookie, "POST", "/api/sets/"+id+"/next", body)
		if status != 200 {
			return status, ""
		}
		return status, got["track"].(map[string]any)["id"].(string)
	}

	// The check-in asks for a calm track: an instrumental listener gets the calm one.
	h.engine.energy, h.engine.mood = "low", "calm"
	if _, got := next(map[string]any{"playing_bpm": 120, "instrumental": true}); got != calm {
		t.Fatalf("calm asked for: got %s, want Calm (%s)", got, calm)
	}
	// It asks for a driving one: the instrumental driving track, not the sung one.
	h.engine.energy, h.engine.mood = "high", "bright euphoric"
	if _, got := next(map[string]any{"playing_bpm": 120, "instrumental": true}); got != driving {
		t.Fatalf("driving asked for, no vocals: got %s, want Driving (%s)", got, driving)
	}
	// The same request from someone happy with vocals gets the sung one, whose mood matches.
	if _, got := next(map[string]any{"playing_bpm": 120}); got != sung {
		t.Fatalf("driving asked for, vocals fine: got %s, want Sung (%s)", got, sung)
	}
	// "Less energy" from the listener overrides the check-in by a level: high becomes medium, which
	// rules nothing out but no longer favours the driving track over the calm one... the driving
	// track is still one level away and the calm one too, so mood decides: none shared, so newest.
	if status, _ := next(map[string]any{"playing_bpm": 120, "instrumental": true, "nudge": -1}); status != 200 {
		t.Fatalf("nudged request found nothing: %d", status)
	}
}

func TestASongAboutTheListenerIsMadeFreshAndStaysPrivate(t *testing.T) {
	h := start(t, nil)
	ctx := context.Background()
	alice, aliceCookie := h.user("alice")
	bob, bobCookie := h.user("bob")
	shared := h.upload(aliceCookie, "Shared", map[string]string{"instrumental": "true"})

	_, set := h.call(aliceCookie, "POST", "/api/sets", map[string]string{"goal": ""})
	setID := set["id"].(string)

	// An ordinary check-in is not enough for a personal song: the server asks for one written for it,
	// and does not fall back to the library even though a track there fits.
	h.call(aliceCookie, "POST", "/api/sets/"+setID+"/reflections", map[string]any{"digest": "x", "instrumental": true})
	if status, need := h.call(aliceCookie, "POST", "/api/sets/"+setID+"/next", map[string]any{"playing_bpm": 120, "personal": true}); status != 409 || need["need"] != "reflection" {
		t.Fatalf("personal song with only an ordinary check-in: %d %v", status, need)
	}

	// The personal check-in tells the engine to describe the listener, and that the song has words
	// even though the listener had chosen instrumental.
	h.call(aliceCookie, "POST", "/api/sets/"+setID+"/reflections", map[string]any{"digest": "x", "instrumental": true, "personal": true, "genre": "soul"})
	asked := h.engine.seen[len(h.engine.seen)-1]
	if !asked.Personal || asked.Genre != "soul" {
		t.Fatalf("the engine was asked for %+v", asked)
	}
	status, pending := h.call(aliceCookie, "POST", "/api/sets/"+setID+"/next", map[string]any{"playing_bpm": 120, "personal": true, "instrumental": true, "genre": "soul"})
	if status != 202 {
		t.Fatalf("personal song: %d %v", status, pending)
	}
	var track map[string]any
	for i := 0; i < 100 && track == nil; i++ {
		time.Sleep(100 * time.Millisecond)
		if status, got := h.call(aliceCookie, "POST", "/api/sets/"+setID+"/next", map[string]any{"playing_bpm": 120, "personal": true, "genre": "soul"}); status == 200 {
			track = got["track"].(map[string]any)
		}
	}
	if track == nil || track["personal"] != true || track["instrumental"] != false || track["genre"] != "tech house" {
		t.Fatalf("personal track: %v", track)
	}
	if h.music.asked[0].Instrumental || h.music.asked[0].Lyrics == "" {
		t.Fatalf("the provider was asked for an instrumental: %+v", h.music.asked[0])
	}
	personalID := track["id"].(string)

	// Its words are not copied into the tracks table, which is not encrypted.
	var lyrics string
	var owner *string
	h.db.Pool.QueryRow(ctx, `select lyrics, private_to::text from tracks where id = $1::uuid`, personalID).Scan(&lyrics, &owner)
	if lyrics != "" || owner == nil || *owner != alice {
		t.Fatalf("stored personal track: lyrics %q, private to %v", lyrics, owner)
	}

	// Alice can list and play it. Bob cannot see it, play it, or be offered it.
	titles := func(cookie *http.Cookie) (ids []string) {
		_, list := h.call(cookie, "GET", "/api/tracks", nil)
		for _, item := range list["tracks"].([]any) {
			ids = append(ids, item.(map[string]any)["id"].(string))
		}
		return ids
	}
	if got := titles(aliceCookie); len(got) != 2 {
		t.Fatalf("alice sees %d tracks, want the shared one and her own", len(got))
	}
	if got := titles(bobCookie); len(got) != 1 || got[0] != shared {
		t.Fatalf("bob sees %v, want only the shared track", got)
	}
	audio := func(cookie *http.Cookie) int {
		request, _ := http.NewRequest("GET", h.server.URL+"/api/tracks/"+personalID+"/audio", nil)
		request.AddCookie(cookie)
		response, _ := http.DefaultClient.Do(request)
		response.Body.Close()
		return response.StatusCode
	}
	if audio(aliceCookie) != 200 || audio(bobCookie) != 404 {
		t.Fatalf("audio: alice %d, bob %d", audio(aliceCookie), audio(bobCookie))
	}
	_, bobSet := h.call(bobCookie, "POST", "/api/sets", map[string]string{"goal": ""})
	for i := 0; i < 3; i++ { // everything Bob can ever be offered
		status, offered := h.call(bobCookie, "POST", "/api/sets/"+bobSet["id"].(string)+"/next", map[string]any{"playing_bpm": 120})
		if status != 200 {
			break
		}
		id := offered["track"].(map[string]any)["id"].(string)
		if id == personalID {
			t.Fatal("bob was offered alice's personal track")
		}
		h.call(bobCookie, "POST", "/api/sets/"+bobSet["id"].(string)+"/plays", map[string]string{"track_id": id})
	}
	// The database enforces it too: Bob cannot read the row, or add a track marked as someone else's.
	var visible int
	h.db.WithUser(ctx, bob, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select count(*) from tracks where id = $1::uuid`, personalID).Scan(&visible)
	})
	if visible != 0 {
		t.Fatal("row-level security let bob read alice's personal track")
	}
	err := h.db.WithUser(ctx, bob, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into tracks (created_by, title, source, file, private_to) values (app_user_id(), 'x', 'upload', 'x.mp3', $1::uuid)`, alice)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("bob added a track private to alice: %v", err)
	}
}

func TestAChangeOfGenreIsNotAnsweredWithAnOldRequest(t *testing.T) {
	h := start(t, nil)
	_, cookie := h.user("alice")
	_, set := h.call(cookie, "POST", "/api/sets", map[string]string{"goal": "focus"})
	id := set["id"].(string)

	// A check-in written while the genre was open.
	h.call(cookie, "POST", "/api/sets/"+id+"/reflections", map[string]any{"digest": "x"})
	// The listener then asks for hip hop. The old check-in asks for the wrong track, so nothing is
	// generated from it; the server asks for a new one instead.
	if status, need := h.call(cookie, "POST", "/api/sets/"+id+"/next", map[string]any{"genre": "hip hop"}); status != 409 || need["need"] != "reflection" {
		t.Fatalf("next after a change of genre: %d %v", status, need)
	}
	if len(h.music.asked) != 0 {
		t.Fatal("a track was generated from a check-in written before the genre changed")
	}
	// The same holds for a change of goal.
	h.call(cookie, "PATCH", "/api/sets/"+id, map[string]string{"goal": "move"})
	if status, need := h.call(cookie, "POST", "/api/sets/"+id+"/next", nil); status != 409 || need["need"] != "reflection" {
		t.Fatalf("next after a change of goal: %d %v", status, need)
	}

	// A check-in written for hip hop is used, and the generator is told hip hop first, even though
	// this check-in strayed and asked for tech house.
	h.call(cookie, "POST", "/api/sets/"+id+"/reflections", map[string]any{"digest": "x", "genre": "hip hop"})
	if h.engine.seen[len(h.engine.seen)-1].Genre != "hip hop" {
		t.Fatalf("the engine was not told the genre: %+v", h.engine.seen[len(h.engine.seen)-1])
	}
	if status, _ := h.call(cookie, "POST", "/api/sets/"+id+"/next", map[string]any{"genre": "hip hop"}); status != 202 {
		t.Fatalf("next with a matching check-in: %d", status)
	}
	for i := 0; i < 50 && h.music.requests() == 0; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if len(h.music.asked) != 1 || !strings.HasPrefix(h.music.asked[0].Style, "hip hop, ") {
		t.Fatalf("the generator was asked for %+v", h.music.asked)
	}
}

func TestATrackComesRoundAgainAfterTenOthers(t *testing.T) {
	h := start(t, nil)
	ctx := context.Background()
	_, cookie := h.user("alice")
	first := h.upload(cookie, "First", nil)
	second := h.upload(cookie, "Second", nil)
	third := h.upload(cookie, "Third", nil)
	_, set := h.call(cookie, "POST", "/api/sets", map[string]string{"goal": ""})
	id := set["id"].(string)
	play := func(track string) {
		if status, _ := h.call(cookie, "POST", "/api/sets/"+id+"/plays", map[string]string{"track_id": track}); status != 204 {
			t.Fatalf("play: %d", status)
		}
	}
	offered := func() string {
		status, got := h.call(cookie, "POST", "/api/sets/"+id+"/next", map[string]any{"playing_bpm": 120})
		if status != 200 {
			return ""
		}
		return got["track"].(map[string]any)["id"].(string)
	}

	// Uploaded tracks are measured for key, bars and phrases as they arrive.
	var camelot string
	var downbeat, phrase *float64
	h.db.Pool.QueryRow(ctx, `select camelot, downbeat, phrase from tracks where id = $1::uuid`, first).Scan(&camelot, &downbeat, &phrase)
	if downbeat == nil || phrase == nil {
		t.Fatalf("an uploaded track was not measured: camelot %q downbeat %v phrase %v", camelot, downbeat, phrase)
	}

	play(first)
	for i := 0; i < 9; i++ { // nine more plays, of the other two
		play([]string{second, third}[i%2])
	}
	if got := offered(); got != "" {
		t.Fatalf("after 9 other plays something was offered (%s); all three were played within the last ten", got)
	}
	play(second)
	if got := offered(); got != first {
		t.Fatalf("after 10 other plays got %q, want the first track back (%s)", got, first)
	}

	// A track stored before the analysis existed is measured when the server starts.
	if _, err := h.db.Pool.Exec(ctx, `update tracks set camelot = '', downbeat = null, phrase = null where id = $1::uuid`, third); err != nil {
		t.Fatal(err)
	}
	h.api.Backfill(ctx)
	h.db.Pool.QueryRow(ctx, `select downbeat, phrase from tracks where id = $1::uuid`, third).Scan(&downbeat, &phrase)
	if downbeat == nil || phrase == nil {
		t.Fatal("the backfill left an older track unmeasured")
	}
}

func TestCamerasBelongToOneAccount(t *testing.T) {
	h := start(t, nil)
	ctx := context.Background()
	alice, aliceCookie := h.user("alice")
	bob, bobCookie := h.user("bob")
	address := "http://127.0.0.1:1984/api/webrtc?src=living-room"

	status, added := h.call(aliceCookie, "POST", "/api/cameras", map[string]string{"name": "Living room", "url": address})
	if status != 201 || added["name"] != "Living room" || added["url"] != address {
		t.Fatalf("add camera: %d %v", status, added)
	}
	id := added["id"].(string)

	// Alice sees it; Bob sees nothing, and cannot remove it.
	_, hers := h.call(aliceCookie, "GET", "/api/cameras", nil)
	if list := hers["cameras"].([]any); len(list) != 1 || list[0].(map[string]any)["url"] != address {
		t.Fatalf("alice's cameras: %v", hers)
	}
	if _, his := h.call(bobCookie, "GET", "/api/cameras", nil); len(his["cameras"].([]any)) != 0 {
		t.Fatalf("bob sees alice's camera: %v", his)
	}
	if status, _ := h.call(bobCookie, "DELETE", "/api/cameras/"+id, nil); status != 404 {
		t.Fatalf("bob removed alice's camera: %d", status)
	}
	// The database enforces the same, and stores neither the name nor the address in the clear.
	var visible int
	h.db.WithUser(ctx, bob, func(tx pgx.Tx) error { return tx.QueryRow(ctx, `select count(*) from cameras`).Scan(&visible) })
	if visible != 0 {
		t.Fatal("row-level security let bob read alice's camera")
	}
	if err := h.db.WithUser(ctx, bob, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into cameras (user_id, name_enc, url_enc) values ($1::uuid, 'x', 'x')`, alice)
		return err
	}); err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("bob added a camera to alice's account: %v", err)
	}
	var name, stored []byte
	h.db.Pool.QueryRow(ctx, `select name_enc, url_enc from cameras where id = $1::uuid`, id).Scan(&name, &stored)
	if bytes.Contains(name, []byte("Living")) || bytes.Contains(stored, []byte("127.0.0.1")) {
		t.Fatal("the camera is stored in the clear")
	}

	// Addresses that are not web addresses, or that carry a password, are refused.
	for _, bad := range []map[string]string{
		{"name": "No address", "url": ""}, {"name": "", "url": address}, {"name": "RTSP", "url": "rtsp://192.168.1.5/stream1"},
		{"name": "Password", "url": "http://admin:secret@192.168.1.5:1984/api/webrtc?src=x"}, {"name": "Script", "url": "javascript:alert(1)"},
	} {
		if status, _ := h.call(aliceCookie, "POST", "/api/cameras", bad); status != 400 {
			t.Errorf("camera %v was accepted: %d", bad, status)
		}
	}

	// Removing it works for its owner, and deleting the account takes its cameras with it.
	if status, _ := h.call(aliceCookie, "DELETE", "/api/cameras/"+id, nil); status != 204 {
		t.Fatalf("remove camera: %d", status)
	}
	h.call(aliceCookie, "POST", "/api/cameras", map[string]string{"name": "Again", "url": address})
	h.call(aliceCookie, "DELETE", "/api/account", nil)
	var left int
	h.db.Pool.QueryRow(ctx, `select count(*) from cameras`).Scan(&left)
	if left != 0 {
		t.Fatalf("%d cameras left after the account was deleted", left)
	}
}
