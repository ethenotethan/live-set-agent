// Package api is the HTTP surface: sign-in, sets, reflections, the next track, and the library.
package api

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ethenotethan/live-set-agent/backend/internal/auth"
	"github.com/ethenotethan/live-set-agent/backend/internal/billing"
	"github.com/ethenotethan/live-set-agent/backend/internal/config"
	"github.com/ethenotethan/live-set-agent/backend/internal/db"
	"github.com/ethenotethan/live-set-agent/backend/internal/library"
	"github.com/ethenotethan/live-set-agent/backend/internal/music"
	"github.com/ethenotethan/live-set-agent/backend/internal/reflect"
	"github.com/ethenotethan/live-set-agent/backend/internal/secret"
)

type Server struct {
	Cfg      config.Config
	DB       *db.DB
	Box      *secret.Box
	Auth     *auth.Auth
	Engine   reflect.Engine // nil when no inference engine is configured
	Provider music.Provider // nil when no music provider is configured
	Library  *library.Library
	Billing  *billing.Client // nil when Stripe is not configured: everything is then free

	// Nothing a request depends on is kept here: sets, check-ins and the tracks being made are all in
	// the database, so any number of servers can run side by side. This only wakes this server's own workers.
	once  sync.Once
	nudge chan struct{}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	user := func(handler http.HandlerFunc) http.Handler { return s.Auth.Require(handler) }

	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		if err := s.DB.Pool.Ping(r.Context()); err != nil {
			fail(w, http.StatusServiceUnavailable, "The database is not answering.")
			return
		}
		reply(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /api/config", s.config)
	mux.HandleFunc("POST /api/auth/dev", s.Auth.DevLogin)
	mux.HandleFunc("GET /api/auth/google/start", s.Auth.GoogleStart)
	mux.HandleFunc("GET /api/auth/google/callback", s.Auth.GoogleCallback)
	mux.HandleFunc("POST /api/auth/logout", s.Auth.Logout)
	mux.Handle("GET /api/me", user(s.Auth.Me))

	mux.Handle("GET /api/sets/current", user(s.currentSet))
	mux.Handle("POST /api/sets", user(s.startSet))
	mux.Handle("PATCH /api/sets/{id}", user(s.updateSet))
	mux.Handle("POST /api/sets/{id}/reflections", user(s.reflect))
	mux.Handle("POST /api/sets/{id}/next", user(s.next))
	mux.Handle("POST /api/sets/{id}/plays", user(s.played))
	mux.Handle("POST /api/sets/{id}/feedback", user(s.feedback))

	mux.Handle("GET /api/cameras", user(s.cameras))
	mux.Handle("POST /api/cameras", user(s.addCamera))
	mux.Handle("DELETE /api/cameras/{id}", user(s.removeCamera))

	mux.Handle("GET /api/account", user(s.account))
	mux.Handle("GET /api/account/export", user(s.export))
	mux.Handle("DELETE /api/account", user(s.deleteAccount))

	mux.Handle("GET /api/admin/overview", user(s.adminOverview))

	mux.Handle("POST /api/billing/checkout", user(s.checkout))
	mux.Handle("POST /api/billing/portal", user(s.portal))
	mux.HandleFunc("POST /api/billing/webhook", s.webhook)

	mux.Handle("GET /api/tracks", user(s.tracks))
	mux.Handle("POST /api/tracks", user(s.upload))
	mux.Handle("GET /api/tracks/{id}/audio", user(s.audio))

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, "There is nothing at that address.")
	})
	mux.HandleFunc("/", s.static)
	return s.sameOrigin(mux)
}

// sameOrigin refuses requests that change something when they come from another site's page.
func (s *Server) sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if r.Method != http.MethodGet && r.Method != http.MethodHead && origin != "" && origin != s.Cfg.PublicURL && !s.devOrigin(origin) {
			fail(w, http.StatusForbidden, "That request came from another site.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// devOrigin lets the frontend's dev server on this machine call the API while the dev login is on.
func (s *Server) devOrigin(origin string) bool {
	parsed, err := url.Parse(origin)
	return s.Cfg.DevLogin && err == nil && (parsed.Hostname() == "localhost" || parsed.Hostname() == "127.0.0.1")
}

func (s *Server) config(w http.ResponseWriter, r *http.Request) {
	name := func(named interface{ Name() string }, missing bool) string {
		if missing {
			return ""
		}
		return named.Name()
	}
	reply(w, http.StatusOK, map[string]any{
		"dev_login": s.Cfg.DevLogin,
		"google":    s.Cfg.GoogleClientID != "",
		"engine":    name(s.Engine, s.Engine == nil),
		"provider":  name(s.Provider, s.Provider == nil),
		"uploads":   s.Cfg.DevLogin,
		"billing":   s.Billing != nil,
		"goals":     reflect.Offered,
	})
}

// static serves the built frontend, and its index page for any path the frontend routes itself.
func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	path := filepath.Join(s.Cfg.StaticDir, filepath.Clean("/"+r.URL.Path))
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		path = filepath.Join(s.Cfg.StaticDir, "index.html")
		if _, err := os.Stat(path); err != nil {
			http.Error(w, "The frontend has not been built yet: run `npm run build` in frontend/.", http.StatusNotFound)
			return
		}
	}
	http.ServeFile(w, r, path)
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

func fail(w http.ResponseWriter, status int, message string) {
	reply(w, status, map[string]string{"error": message})
}

// broken logs what went wrong and tells the client only that something did.
func broken(w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
	fail(w, http.StatusInternalServerError, "Something went wrong on the server.")
}

// read decodes a JSON body of at most limit bytes.
func read(w http.ResponseWriter, r *http.Request, limit int64, into any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "That request is too large.")
		return false
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return true
	}
	if err := json.Unmarshal(raw, into); err != nil {
		fail(w, http.StatusBadRequest, "That request was not valid JSON.")
		return false
	}
	return true
}

var errNotFound = errors.New("not found")
