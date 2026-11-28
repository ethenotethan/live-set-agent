package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ethenotethan/live-set-agent/backend/internal/access"
	"github.com/ethenotethan/live-set-agent/backend/internal/auth"
	"github.com/ethenotethan/live-set-agent/backend/internal/config"
	"github.com/ethenotethan/live-set-agent/backend/internal/db"
	"github.com/ethenotethan/live-set-agent/backend/internal/secret"
)

type harness struct {
	t      *testing.T
	db     *db.DB
	box    *secret.Box
	server *httptest.Server
}

func start(t *testing.T) *harness {
	url, stop, err := db.StartEmbedded(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop() })
	if err := db.Up(url); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	box, _ := secret.New(bytes.Repeat([]byte{7}, 32))
	cfg := config.Config{PublicURL: "https://app.test", Production: true, MusicPrice: 0.08}
	service := &Service{Cfg: cfg, DB: database, Box: box, Auth: auth.New(cfg, database, box)}
	h := &harness{t: t, db: database, box: box, server: httptest.NewServer(service.Handler())}
	t.Cleanup(h.server.Close)
	return h
}

// user creates an account with a live session.
func (h *harness) user(name string) (string, *http.Cookie) {
	ctx := context.Background()
	sealed, _ := h.box.SealString("users.email", name+"@example.com")
	var id string
	if err := h.db.Pool.QueryRow(ctx, `insert into users (subject, email_enc) values ($1, $2) returning id::text`, "test:"+name, sealed).Scan(&id); err != nil {
		h.t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("token-" + name))
	if _, err := h.db.Pool.Exec(ctx, `insert into auth_sessions (token_hash, user_id, expires_at) values ($1, $2::uuid, now() + interval '1 hour')`, sum[:], id); err != nil {
		h.t.Fatal(err)
	}
	return id, &http.Cookie{Name: "lsa_session", Value: "token-" + name}
}

func (h *harness) call(cookie *http.Cookie, method, path, origin string) (int, map[string]any, string) {
	request, _ := http.NewRequest(method, h.server.URL+path, nil)
	if cookie != nil {
		request.AddCookie(cookie)
	}
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		h.t.Fatal(err)
	}
	defer response.Body.Close()
	var raw bytes.Buffer
	raw.ReadFrom(response.Body)
	var out map[string]any
	json.Unmarshal(raw.Bytes(), &out)
	return response.StatusCode, out, raw.String()
}

func (h *harness) exec(sql string, args ...any) {
	h.t.Helper()
	if _, err := h.db.Pool.Exec(context.Background(), sql, args...); err != nil {
		h.t.Fatal(err)
	}
}

// The dashboard answers people whose roles allow it and nobody else, and what it reports adds up.
func TestTheDashboardNeedsAPermission(t *testing.T) {
	h := start(t)
	ctx := context.Background()
	bossID, boss := h.user("boss")
	aliceID, alice := h.user("alice")
	if err := access.Grant(ctx, h.db.Pool, bossID, "admin", ""); err != nil {
		t.Fatal(err)
	}

	// Alice has used the service: a set, a check-in that cost a tenth of a cent, a generated track, a play.
	sealed, _ := h.box.Seal("reflections.body", []byte(`{"scene":"Two people talking in a kitchen."}`))
	var setID, trackID string
	h.db.Pool.QueryRow(ctx, `insert into sets (user_id, status, ended_at) values ($1::uuid, 'stopped', now() + interval '30 minutes') returning id::text`, aliceID).Scan(&setID)
	h.exec(`insert into reflections (set_id, user_id, body_enc, cost_usd) values ($1::uuid, $2::uuid, $3, 0.001)`, setID, aliceID, sealed)
	h.db.Pool.QueryRow(ctx, `insert into tracks (created_by, title, source, file, lyrics) values ($1::uuid, 'First Pulse', 'lyria', 'a.mp3', 'feel it') returning id::text`, aliceID).Scan(&trackID)
	h.exec(`insert into tracks (created_by, title, source, file) values ($1::uuid, 'Mine', 'upload', 'b.mp3')`, aliceID)
	h.exec(`insert into plays (set_id, user_id, track_id) values ($1::uuid, $2::uuid, $3::uuid)`, setID, aliceID, trackID)

	for name, path := range map[string]string{"overview": "/admin-api/overview", "roles": "/admin-api/roles"} {
		if status, _, raw := h.call(alice, "GET", path, ""); status != 404 || strings.Contains(raw, "@") {
			t.Fatalf("%s: someone with no role got %d %s", name, status, raw)
		}
		if status, _, _ := h.call(nil, "GET", path, ""); status != 401 {
			t.Fatalf("%s: a signed-out request got %d", name, status)
		}
	}

	status, body, raw := h.call(boss, "GET", "/admin-api/overview", "")
	if status != 200 {
		t.Fatalf("the admin got %d %s", status, raw)
	}
	if users := body["users"].(map[string]any); users["total"] != 2.0 || users["active_7d"] != 1.0 {
		t.Fatalf("users: %v", users)
	}
	all := body["cost"].([]any)[3].(map[string]any)
	if all["check_ins"] != 1.0 || all["generated"] != 1.0 || all["music_usd"] != 0.08 || all["inference_usd"] != 0.001 {
		t.Fatalf("all-time cost: %v", all)
	}
	if library := body["library"].(map[string]any); library["tracks"] != 2.0 || library["generated"] != 1.0 || library["uploads"] != 1.0 {
		t.Fatalf("library: %v", library)
	}
	people := map[string]map[string]any{}
	for _, one := range body["people"].([]any) {
		person := one.(map[string]any)
		people[person["email"].(string)] = person
	}
	if row := people["alice@example.com"]; row["sets"] != 1.0 || row["generated"] != 1.0 || row["plays"] != 1.0 || len(row["roles"].([]any)) != 0 {
		t.Fatalf("alice's row: %v", row)
	}
	if row := people["boss@example.com"]; len(row["roles"].([]any)) != 1 || row["roles"].([]any)[0] != "admin" {
		t.Fatalf("the admin's row: %v", row)
	}
	// Counts and costs only: nothing a camera saw and no lyric reaches the dashboard.
	if lower := strings.ToLower(raw); strings.Contains(lower, "kitchen") || strings.Contains(lower, "feel it") {
		t.Fatal("the dashboard carries the content of a check-in or a track")
	}
}

// Roles are given and taken away by people allowed to manage them, from the app's own page.
func TestRolesAreManagedByThoseAllowedTo(t *testing.T) {
	h := start(t)
	ctx := context.Background()
	const app = "https://app.test"
	bossID, boss := h.user("boss")
	aliceID, alice := h.user("alice")
	bobID, bob := h.user("bob")
	access.Grant(ctx, h.db.Pool, bossID, "admin", "")

	// An analyst sees the dashboard and cannot change who has access.
	if status, _, raw := h.call(boss, "PUT", "/admin-api/users/"+aliceID+"/roles/analyst", app); status != 204 {
		t.Fatalf("grant: %d %s", status, raw)
	}
	if status, body, _ := h.call(alice, "GET", "/admin-api/overview", ""); status != 200 || body["can_manage_roles"] != false {
		t.Fatalf("an analyst reading the dashboard: %d %v", status, body["can_manage_roles"])
	}
	if status, _, _ := h.call(alice, "PUT", "/admin-api/users/"+bobID+"/roles/admin", app); status != 404 {
		t.Fatalf("an analyst granting a role: %d", status)
	}
	if status, _, _ := h.call(alice, "PUT", "/admin-api/users/"+aliceID+"/roles/admin", app); status != 404 {
		t.Fatalf("an analyst promoting themselves: %d", status)
	}
	if status, _, _ := h.call(bob, "GET", "/admin-api/overview", ""); status != 404 {
		t.Fatalf("someone with no role: %d", status)
	}
	var grantedBy *string
	h.db.Pool.QueryRow(ctx, `select granted_by::text from user_roles where user_id = $1::uuid`, aliceID).Scan(&grantedBy)
	if grantedBy == nil || *grantedBy != bossID {
		t.Fatalf("the grant does not record who made it: %v", grantedBy)
	}

	// Refused: another site's page, a role that does not exist, an account that does not exist, your own role.
	if status, _, _ := h.call(boss, "PUT", "/admin-api/users/"+bobID+"/roles/admin", "https://evil.test"); status != 403 {
		t.Fatalf("a request from another site: %d", status)
	}
	if status, _, _ := h.call(boss, "PUT", "/admin-api/users/"+bobID+"/roles/admin", ""); status != 403 {
		t.Fatalf("a request with no origin: %d", status)
	}
	if status, _, _ := h.call(boss, "PUT", "/admin-api/users/"+bobID+"/roles/owner", app); status != 404 {
		t.Fatalf("a role that does not exist: %d", status)
	}
	if status, _, _ := h.call(boss, "PUT", "/admin-api/users/00000000-0000-0000-0000-000000000000/roles/admin", app); status != 404 {
		t.Fatalf("an account that does not exist: %d", status)
	}
	if status, _, _ := h.call(boss, "DELETE", "/admin-api/users/"+bossID+"/roles/admin", app); status != 409 {
		t.Fatalf("taking your own role away: %d", status)
	}

	if status, _, _ := h.call(boss, "DELETE", "/admin-api/users/"+aliceID+"/roles/analyst", app); status != 204 {
		t.Fatalf("revoke: %d", status)
	}
	if status, _, _ := h.call(alice, "GET", "/admin-api/overview", ""); status != 404 {
		t.Fatalf("after the role was taken away: %d", status)
	}
	if status, body, _ := h.call(boss, "GET", "/admin-api/roles", ""); status != 200 || len(body["roles"].([]any)) != 2 {
		t.Fatalf("roles: %d %v", status, body)
	}
}

// The database role the service works as can read across accounts and manage roles, and nothing more;
// and a listener's own database role can see only their own roles.
func TestTheDatabaseRolesAreLimited(t *testing.T) {
	h := start(t)
	ctx := context.Background()
	bossID, _ := h.user("boss")
	aliceID, _ := h.user("alice")
	access.Grant(ctx, h.db.Pool, bossID, "admin", "")

	for name, sql := range map[string]string{
		"change a user":        `update users set subscription_status = 'active'`,
		"delete a set":         `delete from sets`,
		"add a track":          `insert into tracks (title, source, file) values ('x', 'upload', 'x.mp3')`,
		"read a session token": `select token_hash from auth_sessions`,
		"invent a permission":  `insert into permissions (name, description) values ('admin.everything', 'x')`,
		"widen a role":         `insert into role_permissions (role, permission) values ('analyst', 'admin.roles.manage')`,
	} {
		err := h.db.AsAdmin(ctx, false, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, sql); return err })
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("the admin role could %s: %v", name, err)
		}
	}

	var seen int
	h.db.WithUser(ctx, aliceID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select count(*) from user_roles`).Scan(&seen)
	})
	if seen != 0 {
		t.Errorf("a listener can see %d of other people's roles", seen)
	}
	err := h.db.WithUser(ctx, aliceID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into user_roles (user_id, role) values (app_user_id(), 'admin')`)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("a listener could give themselves a role: %v", err)
	}
	if permissions, _ := access.Permissions(ctx, h.db.Pool, bossID); len(permissions) != 2 {
		t.Errorf("the admin's permissions: %v", permissions)
	}
}
