package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The dashboard answers the people named as admins and nobody else, and what it reports adds up.
func TestTheAdminDashboardIsForAdminsOnly(t *testing.T) {
	h := start(t, nil)
	h.api.Cfg.AdminEmails = []string{"boss@example.com"}
	h.api.Cfg.DevLogin = false // as on a hosted server
	h.api.Cfg.MusicPrice = 0.08
	ctx := context.Background()
	email := func(id, address string) {
		sealed, _ := h.api.Box.SealString("users.email", address)
		if _, err := h.db.Pool.Exec(ctx, `update users set email_enc = $2 where id = $1::uuid`, id, sealed); err != nil {
			t.Fatal(err)
		}
	}
	bossID, boss := h.user("boss")
	email(bossID, "Boss@Example.com") // the comparison ignores case
	aliceID, alice := h.user("alice")
	email(aliceID, "alice@example.com")
	_, nobody := h.user("nobody") // an account with no address at all

	// Alice uses the service: a set, a check-in, a generated track.
	_, made := h.call(alice, "POST", "/api/sets", map[string]string{"goal": "move"})
	setID := made["id"].(string)
	h.call(alice, "POST", "/api/sets/"+setID+"/reflections", map[string]any{"digest": "x", "window": 30})
	h.call(alice, "POST", "/api/sets/"+setID+"/next", nil)
	for i := 0; i < 100 && h.tracksMade("First Pulse") == 0; i++ {
		time.Sleep(50 * time.Millisecond)
	}

	if status, body := h.call(alice, "GET", "/api/admin/overview", nil); status != 404 || len(body) != 0 {
		t.Fatalf("someone who is not an admin got %d %v", status, body)
	}
	if status, _ := h.call(nobody, "GET", "/api/admin/overview", nil); status != 404 {
		t.Fatalf("an account with no address got %d", status)
	}
	if status, _ := h.call(nil, "GET", "/api/admin/overview", nil); status != 401 {
		t.Fatalf("a signed-out request got %d", status)
	}

	status, body := h.call(boss, "GET", "/api/admin/overview", nil)
	if status != 200 {
		t.Fatalf("the admin got %d %v", status, body)
	}
	users := body["users"].(map[string]any)
	if users["total"] != 3.0 || users["active_7d"] != 1.0 {
		t.Fatalf("users: %v", users)
	}
	all := body["cost"].([]any)[3].(map[string]any)
	if all["check_ins"] != 1.0 || all["generated"] != 1.0 || all["music_usd"] != 0.08 || all["inference_usd"] != 0.001 {
		t.Fatalf("all-time cost: %v", all)
	}
	if total := all["total_usd"].(float64); total < 0.0809 || total > 0.0811 {
		t.Fatalf("total cost: %v", total)
	}
	var found map[string]any
	for _, one := range body["people"].([]any) {
		if person := one.(map[string]any); person["email"] == "alice@example.com" {
			found = person
		}
	}
	if found == nil || found["sets"] != 1.0 || found["generated"] != 1.0 || found["check_ins"] != 1.0 {
		t.Fatalf("alice's row: %v", found)
	}
	if today := body["days"].([]any)[0].(map[string]any); today["new_users"] != 3.0 || today["generated"] != 1.0 {
		t.Fatalf("today: %v", today)
	}
	// Counts and costs only: nothing a camera saw, and no goal or lyric, reaches the dashboard.
	encoded, _ := json.Marshal(body)
	if raw := strings.ToLower(string(encoded)); strings.Contains(raw, "kitchen") || strings.Contains(raw, "feel it") {
		t.Fatal("the dashboard carries the content of a check-in")
	}
}
