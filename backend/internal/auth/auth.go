// Package auth signs people in (with Google, or a local dev login) and keeps their session in a cookie.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/ethenotethan/live-set-agent/backend/internal/access"
	"github.com/ethenotethan/live-set-agent/backend/internal/config"
	"github.com/ethenotethan/live-set-agent/backend/internal/db"
	"github.com/ethenotethan/live-set-agent/backend/internal/secret"
)

const (
	sessionCookie = "lsa_session"
	stateCookie   = "lsa_oauth"
	sessionLength = 30 * 24 * time.Hour
)

type Auth struct {
	cfg config.Config
	db  *db.DB
	box *secret.Box

	mu       sync.Mutex // guards the two fields below, which are filled in on first use
	oauth    *oauth2.Config
	verifier *oidc.IDTokenVerifier
}

func New(cfg config.Config, database *db.DB, box *secret.Box) *Auth {
	return &Auth{cfg: cfg, db: database, box: box}
}

type contextKey struct{}

// UserID is the signed-in user's id for a request that passed Require.
func UserID(ctx context.Context) string {
	id, _ := ctx.Value(contextKey{}).(string)
	return id
}

// Require lets a request through only with a live session, and attaches the user's id.
func (a *Auth) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookie)
		if err != nil {
			http.Error(w, `{"error":"Sign in first."}`, http.StatusUnauthorized)
			return
		}
		var userID string
		// Sign-in lookups run as the connection's own role: there is no user yet to scope the query to.
		err = a.db.Pool.QueryRow(r.Context(),
			`select user_id::text from auth_sessions where token_hash = $1 and expires_at > now()`, hash(cookie.Value)).Scan(&userID)
		if err != nil {
			http.Error(w, `{"error":"Sign in first."}`, http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), contextKey{}, userID)))
	})
}

// Me returns the signed-in user's own profile, read through row-level security.
func (a *Auth) Me(w http.ResponseWriter, r *http.Request) {
	var emailEnc, nameEnc []byte
	var status string
	var periodEnd *time.Time
	var permissions []string
	err := a.db.WithUser(r.Context(), UserID(r.Context()), func(tx pgx.Tx) error {
		if err := tx.QueryRow(r.Context(), `select email_enc, name_enc, subscription_status, subscription_period_end from users
			where id = app_user_id()`).Scan(&emailEnc, &nameEnc, &status, &periodEnd); err != nil {
			return err
		}
		// What this person's roles allow, so the page knows which doors to show. The services behind
		// those doors check again for themselves.
		var err error
		permissions, err = access.Permissions(r.Context(), tx, UserID(r.Context()))
		return err
	})
	if err != nil {
		http.Error(w, `{"error":"Sign in first."}`, http.StatusUnauthorized)
		return
	}
	email, _ := a.box.OpenString("users.email", emailEnc)
	name, _ := a.box.OpenString("users.name", nameEnc)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"id": UserID(r.Context()), "email": email, "name": name,
		"subscription_status": status, "subscription_period_end": periodEnd, "permissions": append([]string{}, permissions...)})
}

// DevLogin signs in as a local user without Google. It exists only when Google is not configured.
func (a *Auth) DevLogin(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.DevLogin {
		http.NotFound(w, r)
		return
	}
	if err := a.signIn(w, r, "dev:local", "", "Local user"); err != nil {
		http.Error(w, `{"error":"Could not sign in."}`, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		a.db.Pool.Exec(r.Context(), `delete from auth_sessions where token_hash = $1`, hash(cookie.Value))
	}
	http.SetCookie(w, a.cookie(sessionCookie, "", -1))
	w.WriteHeader(http.StatusNoContent)
}

// google prepares the sign-in settings the first time they are needed, by asking Google's sign-in
// service for its addresses and signing keys. A failure is not remembered, so the next attempt retries.
func (a *Auth) google(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.oauth != nil {
		return nil
	}
	if a.cfg.GoogleClientID == "" || a.cfg.GoogleClientSecret == "" {
		return errors.New("Google sign-in is not configured")
	}
	provider, err := oidc.NewProvider(ctx, a.cfg.GoogleIssuer)
	if err != nil {
		return err
	}
	a.verifier = provider.Verifier(&oidc.Config{ClientID: a.cfg.GoogleClientID})
	a.oauth = &oauth2.Config{ClientID: a.cfg.GoogleClientID, ClientSecret: a.cfg.GoogleClientSecret,
		Endpoint: provider.Endpoint(), RedirectURL: a.cfg.PublicURL + "/api/auth/google/callback",
		Scopes: []string{oidc.ScopeOpenID, "email", "profile"}}
	return nil
}

// failed sends the browser back to the sign-in page with a short code saying what went wrong; the
// page turns the code into a sentence. Details go to the server log, never to the browser.
func (a *Auth) failed(w http.ResponseWriter, r *http.Request, code string, err error) {
	if err != nil {
		log.Printf("google sign-in (%s): %v", code, err)
	}
	http.SetCookie(w, a.cookie(stateCookie, "", -1))
	http.Redirect(w, r, "/?signin="+code, http.StatusFound)
}

// GoogleStart sends the browser to Google. Three values wait in a short-lived cookie for the way
// back: a state (proves the answer belongs to this browser), a PKCE verifier (proves the code is
// redeemed by whoever asked for it) and a nonce (proves the identity token was issued for this attempt).
func (a *Auth) GoogleStart(w http.ResponseWriter, r *http.Request) {
	if err := a.google(r.Context()); err != nil {
		a.failed(w, r, "unavailable", err)
		return
	}
	state, verifier, nonce := token(), oauth2.GenerateVerifier(), token()
	http.SetCookie(w, a.cookie(stateCookie, state+"."+verifier+"."+nonce, 600))
	http.Redirect(w, r, a.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce),
		oauth2.SetAuthURLParam("prompt", "select_account")), http.StatusFound)
}

// GoogleCallback checks what Google sent back, finds or creates the user, and starts a session.
func (a *Auth) GoogleCallback(w http.ResponseWriter, r *http.Request) {
	if err := a.google(r.Context()); err != nil {
		a.failed(w, r, "unavailable", err)
		return
	}
	var waiting []string
	if pending, err := r.Cookie(stateCookie); err == nil {
		waiting = strings.Split(pending.Value, ".")
	}
	if len(waiting) != 3 || waiting[0] == "" || r.URL.Query().Get("state") != waiting[0] {
		a.failed(w, r, "state", nil)
		return
	}
	if denied := r.URL.Query().Get("error"); denied != "" { // the person pressed Cancel at Google
		a.failed(w, r, "cancelled", nil)
		return
	}
	exchanged, err := a.oauth.Exchange(r.Context(), r.URL.Query().Get("code"), oauth2.VerifierOption(waiting[1]))
	if err != nil {
		a.failed(w, r, "exchange", err)
		return
	}
	raw, _ := exchanged.Extra("id_token").(string)
	idToken, err := a.verifier.Verify(r.Context(), raw) // signature, issuer, audience and expiry
	if err != nil {
		a.failed(w, r, "token", err)
		return
	}
	if idToken.Nonce != waiting[2] {
		a.failed(w, r, "token", errors.New("the identity token's nonce does not match"))
		return
	}
	var claims struct {
		Email    string `json:"email"`
		Verified bool   `json:"email_verified"`
		Name     string `json:"name"`
	}
	if err := idToken.Claims(&claims); err != nil || !claims.Verified || claims.Email == "" {
		a.failed(w, r, "unverified", err)
		return
	}
	// The subject is Google's permanent id for the account. Email addresses can change hands, so the
	// account is never looked up by email.
	if err := a.signIn(w, r, "google:"+idToken.Subject, claims.Email, claims.Name); err != nil {
		a.failed(w, r, "server", err)
		return
	}
	http.SetCookie(w, a.cookie(stateCookie, "", -1))
	http.Redirect(w, r, "/", http.StatusFound)
}

// signIn finds or creates the user for a subject and sets a new session cookie.
func (a *Auth) signIn(w http.ResponseWriter, r *http.Request, subject, email, name string) error {
	emailEnc, err := a.box.SealString("users.email", email)
	if err != nil {
		return err
	}
	nameEnc, err := a.box.SealString("users.name", name)
	if err != nil {
		return err
	}
	var userID string
	err = a.db.Pool.QueryRow(r.Context(), `
		insert into users (subject, email_enc, name_enc) values ($1, $2, $3)
		on conflict (subject) do update set email_enc = excluded.email_enc, name_enc = excluded.name_enc, last_seen_at = now()
		returning id::text`, subject, emailEnc, nameEnc).Scan(&userID)
	if err != nil {
		return err
	}
	session := token()
	if _, err := a.db.Pool.Exec(r.Context(), `insert into auth_sessions (token_hash, user_id, expires_at) values ($1, $2::uuid, $3)`,
		hash(session), userID, time.Now().Add(sessionLength)); err != nil {
		return err
	}
	http.SetCookie(w, a.cookie(sessionCookie, session, int(sessionLength.Seconds())))
	return nil
}

func (a *Auth) cookie(name, value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(a.cfg.PublicURL, "https://")}
}

func token() string {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func hash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
