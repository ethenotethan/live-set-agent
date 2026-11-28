package api

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"
)

// begin starts a set for a new user and runs one check-in, so the set has a track to ask for.
func begin(t *testing.T, h *harness, name string) (cookie *http.Cookie, setID string) {
	t.Helper()
	_, cookie = h.user(name)
	_, made := h.call(cookie, "POST", "/api/sets", map[string]any{"goal": "move"})
	setID, _ = made["id"].(string)
	if status, body := h.call(cookie, "POST", "/api/sets/"+setID+"/reflections", map[string]any{"window": 30, "digest": "t=1 people=2"}); status != 201 {
		t.Fatalf("check-in: %d %v", status, body)
	}
	return cookie, setID
}

func (h *harness) tracksMade(title string) (n int) {
	h.db.Pool.QueryRow(context.Background(), `select count(*) from tracks where title = $1`, title).Scan(&n)
	return n
}

// Two servers share one database. A track asked for through one is handed over by the other, and
// however the requests fall across them, the provider is paid once.
func TestTwoServersShareTheWorkOfMakingATrack(t *testing.T) {
	a := start(t, nil)
	b := a.another(true)
	cookie, setID := begin(t, a, "alice")

	var wait sync.WaitGroup
	for i := range 12 { // the browser asks again and again, and the requests land on either server
		wait.Add(1)
		go func() {
			defer wait.Done()
			server := a
			if i%2 == 1 {
				server = b
			}
			server.call(cookie, "POST", "/api/sets/"+setID+"/next", nil)
		}()
	}
	wait.Wait()

	var track map[string]any
	for i := 0; i < 100 && track == nil; i++ {
		time.Sleep(50 * time.Millisecond)
		if status, got := b.call(cookie, "POST", "/api/sets/"+setID+"/next", nil); status == 200 && got["from"] == "generated" {
			track = got["track"].(map[string]any)
		}
	}
	// One of the twelve may already have been handed the track; either way it was made once.
	if n := a.music.requests(); n != 1 {
		t.Fatalf("the provider was asked %d times, want 1", n)
	}
	if n := a.tracksMade("First Pulse"); n != 1 {
		t.Fatalf("%d tracks were filed, want 1", n)
	}
	var ready, delivered int
	a.db.Pool.QueryRow(context.Background(), `select count(*) filter (where status = 'ready'), count(delivered_at) from generations where set_id = $1::uuid`, setID).Scan(&ready, &delivered)
	if ready != 1 || delivered != 1 {
		t.Fatalf("generations: %d ready, %d handed over, want 1 and 1", ready, delivered)
	}
}

// A server that stalls or dies while making a track loses its lease, and another server makes the
// track. If the first one comes back, what it made is not filed a second time.
func TestAnotherServerTakesOverWhenOneStops(t *testing.T) {
	a := start(t, nil)
	a.music.hold = make(chan struct{})
	cookie, setID := begin(t, a, "alice")
	if status, _ := a.call(cookie, "POST", "/api/sets/"+setID+"/next", nil); status != 202 {
		t.Fatalf("next: %d", status)
	}
	ctx := context.Background()
	for i := 0; i < 100 && a.music.requests() == 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if a.music.requests() != 1 {
		t.Fatal("the first server never started the work")
	}
	// The first server is now stuck. Its lease runs out.
	if _, err := a.db.Pool.Exec(ctx, `update generations set leased_until = now() - interval '1 minute' where set_id = $1::uuid`, setID); err != nil {
		t.Fatal(err)
	}
	b := a.another(true)
	var track map[string]any
	for i := 0; i < 100 && track == nil; i++ {
		time.Sleep(50 * time.Millisecond)
		if status, got := b.call(cookie, "POST", "/api/sets/"+setID+"/next", nil); status == 200 {
			track = got["track"].(map[string]any)
		}
	}
	if track == nil || track["title"] != "First Pulse" {
		t.Fatalf("the second server did not finish the track: %v", track)
	}
	close(a.music.hold) // the first server wakes up with a track of its own
	time.Sleep(300 * time.Millisecond)
	if n := a.tracksMade("First Pulse"); n != 1 {
		t.Fatalf("%d tracks were filed, want 1", n)
	}
}

// Work that keeps losing its server is given up on, and the listener is told, so a fault cannot
// turn into paying for the same track over and over.
func TestWorkThatKeepsFailingIsGivenUp(t *testing.T) {
	h := start(t, nil)
	h.music.hold = make(chan struct{})
	defer close(h.music.hold)
	cookie, setID := begin(t, h, "alice")
	h.call(cookie, "POST", "/api/sets/"+setID+"/next", nil)
	ctx := context.Background()
	if _, err := h.db.Pool.Exec(ctx, `update generations set status = 'running', attempts = $2, leased_until = now() - interval '1 minute' where set_id = $1::uuid`, setID, maxAttempts); err != nil {
		t.Fatal(err)
	}
	status := 0
	for i := 0; i < 100 && status != 502; i++ {
		time.Sleep(50 * time.Millisecond)
		status, _ = h.call(cookie, "POST", "/api/sets/"+setID+"/next", nil)
	}
	if status != 502 {
		t.Fatalf("next: %d, want 502", status)
	}
}

// A check-in running on one server keeps a second from starting on another, and the mark does not
// outlive a server that died holding it.
func TestOneCheckInAtATimeAcrossServers(t *testing.T) {
	a := start(t, nil)
	b := a.another(false)
	cookie, setID := begin(t, a, "alice")
	ctx := context.Background()
	checkIn := func(h *harness) int {
		status, _ := h.call(cookie, "POST", "/api/sets/"+setID+"/reflections", map[string]any{"window": 30, "digest": "t=2 people=2"})
		return status
	}
	var held *time.Time
	a.db.Pool.QueryRow(ctx, `select reflecting_until from sets where id = $1::uuid`, setID).Scan(&held)
	if held != nil {
		t.Fatal("a finished check-in left its mark on the set")
	}
	a.db.Pool.Exec(ctx, `update sets set reflecting_until = now() + interval '1 minute' where id = $1::uuid`, setID)
	if status := checkIn(b); status != 409 {
		t.Fatalf("a second check-in while one runs: %d, want 409", status)
	}
	a.db.Pool.Exec(ctx, `update sets set reflecting_until = now() - interval '1 second' where id = $1::uuid`, setID)
	if status := checkIn(b); status != 201 {
		t.Fatalf("a check-in after the mark ran out: %d, want 201", status)
	}
}
