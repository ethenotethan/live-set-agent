// Package auth signs people in (with Google, or a local dev login) and keeps their session in a cookie.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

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

	once     sync.Once
	oauth    *oauth2.Config
	verifier *oidc.IDTokenVerifier
	setupErr error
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
	err := a.db.WithUser(r.Context(), UserID(r.Context()), func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), `select email_enc, name_enc, subscription_status, subscription_period_end from users
			where id = app_user_id()`).Scan(&emailEnc, &nameEnc, &status, &periodEnd)
	})
	if err != nil {
		http.Error(w, `{"error":"Sign in first."}`, http.StatusUnauthorized)
		return
	}
	email, _ := a.box.OpenString("users.email", emailEnc)
	name, _ := a.box.OpenString("users.name", nameEnc)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"id": UserID(r.Context()), "email": email, "name": name,
		"subscription_status": status, "subscription_period_end": periodEnd})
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

func (a *Auth) google(ctx context.Context) error {
	a.once.Do(func() {
		if a.cfg.GoogleClientID == "" {
			a.setupErr = errors.New("Google sign-in is not configured")
			return
		}
		provider, err := oidc.NewProvider(ctx, "https://accounts.google.com")
		if err != nil {
			a.setupErr = err
			return
		}
		a.oauth = &oauth2.Config{ClientID: a.cfg.GoogleClientID, ClientSecret: a.cfg.GoogleClientSecret,
			Endpoint: provider.Endpoint(), RedirectURL: a.cfg.PublicURL + "/api/auth/google/callback",
			Scopes: []string{oidc.ScopeOpenID, "email", "profile"}}
		a.verifier = provider.Verifier(&oidc.Config{ClientID: a.cfg.GoogleClientID})
	})
	return a.setupErr
}

// GoogleStart sends the browser to Google. The state and the PKCE verifier wait in a short-lived cookie.
func (a *Auth) GoogleStart(w http.ResponseWriter, r *http.Request) {
	if err := a.google(r.Context()); err != nil {
		http.Error(w, "Google sign-in is not available.", http.StatusServiceUnavailable)
		return
	}
	state, verifier := token(), oauth2.GenerateVerifier()
	pending := a.cookie(stateCookie, state+"."+verifier, 600)
	http.SetCookie(w, pending)
	http.Redirect(w, r, a.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier)), http.StatusFound)
}

// GoogleCallback checks what Google sent back, finds or creates the user, and starts a session.
func (a *Auth) GoogleCallback(w http.ResponseWriter, r *http.Request) {
	if err := a.google(r.Context()); err != nil {
		http.Error(w, "Google sign-in is not available.", http.StatusServiceUnavailable)
		return
	}
	pending, err := r.Cookie(stateCookie)
	state, verifier, ok := "", "", false
	if err == nil {
		state, verifier, ok = strings.Cut(pending.Value, ".")
	}
	http.SetCookie(w, a.cookie(stateCookie, "", -1))
	if !ok || state == "" || r.URL.Query().Get("state") != state {
		http.Error(w, "The sign-in did not start in this browser. Try again.", http.StatusBadRequest)
		return
	}
	exchanged, err := a.oauth.Exchange(r.Context(), r.URL.Query().Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		http.Error(w, "Google did not confirm the sign-in. Try again.", http.StatusBadGateway)
		return
	}
	raw, _ := exchanged.Extra("id_token").(string)
	idToken, err := a.verifier.Verify(r.Context(), raw)
	if err != nil {
		http.Error(w, "Google's answer could not be verified.", http.StatusBadGateway)
		return
	}
	var claims struct {
		Email    string `json:"email"`
		Verified bool   `json:"email_verified"`
		Name     string `json:"name"`
	}
	if err := idToken.Claims(&claims); err != nil || !claims.Verified {
		http.Error(w, "That Google account has no verified email address.", http.StatusForbidden)
		return
	}
	if err := a.signIn(w, r, "google:"+idToken.Subject, claims.Email, claims.Name); err != nil {
		http.Error(w, "Could not sign in.", http.StatusInternalServerError)
		return
	}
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
