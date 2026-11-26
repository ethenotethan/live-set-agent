package auth

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/ethenotethan/live-set-agent/backend/internal/config"
	"github.com/ethenotethan/live-set-agent/backend/internal/db"
	"github.com/ethenotethan/live-set-agent/backend/internal/secret"
)

var b64 = base64.RawURLEncoding

// fakeGoogle is a stand-in for Google's sign-in service: it publishes its addresses and signing key,
// and redeems a code for an identity token the way Google does.
type fakeGoogle struct {
	t         *testing.T
	server    *httptest.Server
	key       *rsa.PrivateKey // the key it publishes
	signWith  *rsa.PrivateKey // the key it actually signs with; a test can make this differ
	challenge string          // the PKCE challenge the app sent with the sign-in request
	claims    map[string]any  // what the next identity token says
	redeemed  int
}

func newFakeGoogle(t *testing.T) *fakeGoogle {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	g := &fakeGoogle{t: t, key: key, signWith: key}
	g.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]any{"issuer": g.server.URL, "authorization_endpoint": g.server.URL + "/auth",
				"token_endpoint": g.server.URL + "/token", "jwks_uri": g.server.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]string{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k1",
				"n": b64.EncodeToString(key.N.Bytes()), "e": b64.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
		case "/token":
			r.ParseForm()
			id, password, _ := r.BasicAuth()
			if id == "" {
				id, password = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
			}
			proof := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if id != "client-id" || password != "client-secret" || r.PostForm.Get("code") != "good-code" || b64.EncodeToString(proof[:]) != g.challenge {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
			g.redeemed++
			json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 3600, "id_token": g.token()})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.server.Close)
	return g
}

// token signs the current claims as a JWT.
func (g *fakeGoogle) token() string {
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": "k1"})
	body, _ := json.Marshal(g.claims)
	signed := b64.EncodeToString(header) + "." + b64.EncodeToString(body)
	digest := sha256.Sum256([]byte(signed))
	signature, err := rsa.SignPKCS1v15(rand.Reader, g.signWith, crypto.SHA256, digest[:])
	if err != nil {
		g.t.Fatal(err)
	}
	return signed + "." + b64.EncodeToString(signature)
}

type browser struct {
	t      *testing.T
	client *http.Client
	app    string
}

func newBrowser(t *testing.T, app string) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, app: app, client: &http.Client{Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// get fetches a path on the app and returns the status and where it redirects to.
func (b *browser) get(path string) (int, *url.URL) {
	response, err := b.client.Get(b.app + path)
	if err != nil {
		b.t.Fatal(err)
	}
	response.Body.Close()
	to, _ := response.Location()
	return response.StatusCode, to
}

func (b *browser) me() (int, map[string]any) {
	response, err := b.client.Get(b.app + "/api/me")
	if err != nil {
		b.t.Fatal(err)
	}
	defer response.Body.Close()
	var body map[string]any
	json.NewDecoder(response.Body).Decode(&body)
	return response.StatusCode, body
}

func TestGoogleSignIn(t *testing.T) {
	address, stop, err := db.StartEmbedded(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if err := db.Up(address); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	database, err := db.Open(ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	box, _ := secret.New(bytes.Repeat([]byte{9}, 32))

	google := newFakeGoogle(t)
	var auth *Auth
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/auth/google/start", func(w http.ResponseWriter, r *http.Request) { auth.GoogleStart(w, r) })
	mux.HandleFunc("GET /api/auth/google/callback", func(w http.ResponseWriter, r *http.Request) { auth.GoogleCallback(w, r) })
	mux.HandleFunc("POST /api/auth/logout", func(w http.ResponseWriter, r *http.Request) { auth.Logout(w, r) })
	mux.HandleFunc("POST /api/auth/dev", func(w http.ResponseWriter, r *http.Request) { auth.DevLogin(w, r) })
	mux.Handle("GET /api/me", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { auth.Require(http.HandlerFunc(auth.Me)).ServeHTTP(w, r) }))
	app := httptest.NewServer(mux)
	defer app.Close()
	auth = New(config.Config{PublicURL: app.URL, GoogleClientID: "client-id", GoogleClientSecret: "client-secret", GoogleIssuer: google.server.URL}, database, box)

	// begin starts a sign-in and returns the state the app sent, having given the fake Google the
	// identity it should vouch for.
	begin := func(b *browser, claims map[string]any) string {
		status, to := b.get("/api/auth/google/start")
		if status != 302 || to.Host != google.server.Listener.Addr().String() || to.Path != "/auth" {
			t.Fatalf("start: %d -> %v", status, to)
		}
		query := to.Query()
		if query.Get("client_id") != "client-id" || query.Get("redirect_uri") != app.URL+"/api/auth/google/callback" ||
			query.Get("scope") != "openid email profile" || query.Get("code_challenge_method") != "S256" || query.Get("state") == "" || query.Get("nonce") == "" {
			t.Fatalf("sign-in request: %v", query)
		}
		google.challenge = query.Get("code_challenge")
		google.claims = map[string]any{"iss": google.server.URL, "aud": "client-id", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "nonce": query.Get("nonce")}
		for key, value := range claims {
			google.claims[key] = value
		}
		return query.Get("state")
	}
	alice := map[string]any{"sub": "1001", "email": "alice@example.com", "email_verified": true, "name": "Alice A"}

	// The whole way through: signed in, with the profile Google vouched for.
	b := newBrowser(t, app.URL)
	if status, _ := b.me(); status != 401 {
		t.Fatalf("signed out: %d", status)
	}
	state := begin(b, alice)
	if status, to := b.get("/api/auth/google/callback?code=good-code&state=" + state); status != 302 || to.Path != "/" || to.RawQuery != "" {
		t.Fatalf("callback: %d -> %v", status, to)
	}
	status, me := b.me()
	if status != 200 || me["email"] != "alice@example.com" || me["name"] != "Alice A" {
		t.Fatalf("me: %d %v", status, me)
	}
	aliceID := me["id"]

	// The email and name are stored encrypted, the account is keyed by Google's id, and the session
	// cookie is stored only as a hash.
	var subject string
	var emailEnc []byte
	database.Pool.QueryRow(ctx, `select subject, email_enc from users`).Scan(&subject, &emailEnc)
	if subject != "google:1001" || len(emailEnc) == 0 || bytes.Contains(emailEnc, []byte("alice")) {
		t.Fatalf("stored user: %q %q", subject, emailEnc)
	}
	appURL, _ := url.Parse(app.URL)
	for _, cookie := range b.client.Jar.Cookies(appURL) {
		var found bool
		database.Pool.QueryRow(ctx, `select exists (select from auth_sessions where token_hash = $1)`, []byte(cookie.Value)).Scan(&found)
		if cookie.Name == sessionCookie && found {
			t.Fatal("the session cookie is stored as it is, not as a hash")
		}
	}

	// A replayed callback is refused: the state was used up, and Google is not asked again.
	redeemed := google.redeemed
	if status, to := b.get("/api/auth/google/callback?code=good-code&state=" + state); status != 302 || to.Query().Get("signin") != "state" {
		t.Fatalf("replayed callback: %d -> %v", status, to)
	}
	if google.redeemed != redeemed {
		t.Fatal("a replayed callback reached Google")
	}

	// Signing in again from another browser is the same account, with the name refreshed.
	second := newBrowser(t, app.URL)
	state = begin(second, map[string]any{"sub": "1001", "email": "alice@example.com", "email_verified": true, "name": "Alice B"})
	second.get("/api/auth/google/callback?code=good-code&state=" + state)
	if _, me := second.me(); me["id"] != aliceID || me["name"] != "Alice B" {
		t.Fatalf("second sign-in: %v (first id %v)", me, aliceID)
	}
	var users int
	database.Pool.QueryRow(ctx, `select count(*) from users`).Scan(&users)
	if users != 1 {
		t.Fatalf("%d users after two sign-ins by one person", users)
	}

	// Signing out ends that browser's session and leaves the other one alone.
	response, _ := second.client.Post(app.URL+"/api/auth/logout", "", nil)
	response.Body.Close()
	if status, _ := second.me(); status != 401 {
		t.Fatalf("after signing out: %d", status)
	}
	if status, _ := b.me(); status != 200 {
		t.Fatalf("the other browser was signed out too: %d", status)
	}

	// Everything that should stop a sign-in does, and none of it leaves a session behind.
	otherKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	refused := []struct {
		name   string
		claims map[string]any
		tamper func(state string) string // returns the callback query
		before func()
		want   string
	}{
		{name: "a state from somewhere else", claims: alice, want: "state",
			tamper: func(string) string { return "code=good-code&state=made-up" }},
		{name: "a wrong code", claims: alice, want: "exchange",
			tamper: func(state string) string { return "code=stolen&state=" + state }},
		{name: "cancelling at Google", claims: alice, want: "cancelled",
			tamper: func(state string) string { return "error=access_denied&state=" + state }},
		{name: "an unverified email", claims: map[string]any{"sub": "2002", "email": "eve@example.com", "email_verified": false}, want: "unverified"},
		{name: "a token for another app", claims: map[string]any{"sub": "2002", "email": "eve@example.com", "email_verified": true, "aud": "someone-else"}, want: "token"},
		{name: "a token from another issuer", claims: map[string]any{"sub": "2002", "email": "eve@example.com", "email_verified": true, "iss": "https://evil.example"}, want: "token"},
		{name: "an expired token", claims: map[string]any{"sub": "2002", "email": "eve@example.com", "email_verified": true, "exp": time.Now().Add(-time.Hour).Unix()}, want: "token"},
		{name: "a token for an earlier attempt", claims: map[string]any{"sub": "2002", "email": "eve@example.com", "email_verified": true, "nonce": "stale"}, want: "token"},
		{name: "a token signed by someone else", claims: map[string]any{"sub": "2002", "email": "eve@example.com", "email_verified": true}, want: "token",
			before: func() { google.signWith = otherKey }},
	}
	for _, c := range refused {
		google.signWith = google.key
		if c.before != nil {
			c.before()
		}
		attempt := newBrowser(t, app.URL)
		query := "code=good-code&state=" + begin(attempt, c.claims)
		if c.tamper != nil {
			query = c.tamper(query[len("code=good-code&state="):])
		}
		status, to := attempt.get("/api/auth/google/callback?" + query)
		if status != 302 || to.Path != "/" || to.Query().Get("signin") != c.want {
			t.Errorf("%s: %d -> %v, want signin=%s", c.name, status, to, c.want)
		}
		if status, _ := attempt.me(); status != 401 {
			t.Errorf("%s: left a session behind", c.name)
		}
	}
	database.Pool.QueryRow(ctx, `select count(*) from users`).Scan(&users)
	if users != 1 {
		t.Fatalf("a refused sign-in created a user: %d users", users)
	}

	// With Google configured, the no-account dev login does not exist.
	response, _ = newBrowser(t, app.URL).client.Post(app.URL+"/api/auth/dev", "", nil)
	response.Body.Close()
	if response.StatusCode != 404 {
		t.Fatalf("dev login with Google configured: %d", response.StatusCode)
	}
}
