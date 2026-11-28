// Package config reads the server's settings from the environment.
package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type Config struct {
	Addr        string // listen address
	PublicURL   string // where browsers reach the server; used for sign-in redirects and the Origin check
	DatabaseURL string // empty starts a local Postgres under DataDir
	DataDir     string // local Postgres files, the dev encryption key
	TracksDir   string // audio files of the track library, when no bucket is configured
	S3Endpoint  string // an S3-compatible service: Cloudflare R2, Google Cloud Storage, AWS S3, MinIO
	S3Bucket    string // set this to keep the audio in a bucket instead of on disk
	S3AccessKey string
	S3SecretKey string
	S3Region    string
	StaticDir   string // the built frontend
	DataKey     []byte // 32 bytes; encrypts personal columns before they reach Postgres
	Production  bool   // ENV=production: a hosted server, with none of the local conveniences

	GoogleClientID     string
	GoogleClientSecret string
	GoogleIssuer       string // Google\'s sign-in service; only tests point it elsewhere
	DevLogin           bool   // sign in without Google; on only when Google is not configured

	Inference         string // "openai" (any OpenAI-compatible endpoint), "cli" or "auto"
	InferenceBaseURL  string // for example https://api.example.com/v1
	InferenceAPIKey   string
	InferenceModel    string
	InferencePriceIn  float64 // dollars per million tokens; only used to report cost
	InferencePriceOut float64
	ReflectLimit      int    // most reflections one set may run
	MusicProvider     string // "lyria", "suno-cli", "none" or "auto"
	GenerateLimit     int    // most tracks one set may have generated
	TrackSeconds      int    // how long a generated track is asked to be
	GeminiAPIKey      string
	Workers           int      // tracks this server makes at once; 0 leaves that work to other servers
	MusicPrice        float64  // dollars a generated track costs; only used to report cost
	AdminEmails       []string // the people who may open the admin dashboard, by the address they sign in with

	StripeSecretKey     string // all three Stripe values together turn billing on
	StripeWebhookSecret string
	StripePriceID       string
	StripeTrialDays     int
}

func env(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(key)); err == nil {
		return n
	}
	return fallback
}

func envFloat(key string) float64 {
	value, _ := strconv.ParseFloat(os.Getenv(key), 64)
	return value
}

// loadDotEnv reads KEY=VALUE lines from a .env file in the working directory, if there is one, so
// secrets for local use can live in a file that git ignores instead of in shell history. Values
// already in the environment win, and a hosted server has no such file.
func loadDotEnv() {
	raw, err := os.ReadFile(".env")
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		key, value, found := strings.Cut(line, "=")
		if !found || strings.HasPrefix(line, "#") {
			continue
		}
		key = strings.TrimSpace(key)
		if hash := strings.Index(value, " #"); hash >= 0 { // a trailing comment
			value = value[:hash]
		}
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		if _, set := os.LookupEnv(key); !set && value != "" {
			os.Setenv(key, value)
		}
	}
}

func Load() (Config, error) {
	loadDotEnv()
	port := env("PORT", "8770")
	c := Config{
		Addr:                env("ADDR", "127.0.0.1:"+port),
		PublicURL:           strings.TrimRight(env("PUBLIC_URL", "http://127.0.0.1:"+port), "/"),
		DatabaseURL:         os.Getenv("DATABASE_URL"),
		DataDir:             env("DATA_DIR", "data"),
		StaticDir:           env("STATIC_DIR", "../frontend/dist"),
		GoogleClientID:      os.Getenv("GOOGLE_CLIENT_ID"),
		GoogleClientSecret:  os.Getenv("GOOGLE_CLIENT_SECRET"),
		GoogleIssuer:        "https://accounts.google.com",
		Inference:           env("INFERENCE", "auto"),
		InferenceBaseURL:    os.Getenv("INFERENCE_BASE_URL"),
		InferenceAPIKey:     os.Getenv("INFERENCE_API_KEY"),
		InferenceModel:      os.Getenv("INFERENCE_MODEL"),
		InferencePriceIn:    envFloat("INFERENCE_PRICE_IN"),
		InferencePriceOut:   envFloat("INFERENCE_PRICE_OUT"),
		ReflectLimit:        envInt("REFLECT_LIMIT", 80),
		MusicProvider:       env("MUSIC_PROVIDER", "auto"),
		GenerateLimit:       envInt("GENERATE_LIMIT", 15),
		TrackSeconds:        envInt("TRACK_SECONDS", 240),
		Workers:             envInt("WORKERS", 2),
		MusicPrice:          0.08,
		GeminiAPIKey:        os.Getenv("GEMINI_API_KEY"),
		S3Endpoint:          os.Getenv("S3_ENDPOINT"),
		S3Bucket:            os.Getenv("S3_BUCKET"),
		S3AccessKey:         os.Getenv("S3_ACCESS_KEY_ID"),
		S3SecretKey:         os.Getenv("S3_SECRET_ACCESS_KEY"),
		S3Region:            os.Getenv("S3_REGION"),
		StripeSecretKey:     os.Getenv("STRIPE_SECRET_KEY"),
		StripeWebhookSecret: os.Getenv("STRIPE_WEBHOOK_SECRET"),
		StripePriceID:       os.Getenv("STRIPE_PRICE_ID"),
		StripeTrialDays:     envInt("STRIPE_TRIAL_DAYS", 0),
	}
	if raw := os.Getenv("MUSIC_PRICE_USD"); raw != "" {
		c.MusicPrice = envFloat("MUSIC_PRICE_USD")
	}
	for _, email := range strings.Split(os.Getenv("ADMIN_EMAILS"), ",") {
		if email = strings.ToLower(strings.TrimSpace(email)); email != "" {
			c.AdminEmails = append(c.AdminEmails, email)
		}
	}
	c.TracksDir = env("TRACKS_DIR", filepath.Join(c.DataDir, "tracks"))
	google := c.GoogleClientID != "" && c.GoogleClientSecret != ""
	c.DevLogin = !google
	if raw := os.Getenv("DEV_LOGIN"); raw != "" {
		c.DevLogin = raw == "1" || raw == "true"
	}
	if !google && !c.DevLogin {
		return c, errors.New("no way to sign in: set GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET, or DEV_LOGIN=1")
	}

	c.Production = env("ENV", "") == "production"
	if c.Production {
		// A hosted server must never fall back to the conveniences meant for one person's machine.
		switch {
		case c.DatabaseURL == "":
			return c, errors.New("production needs DATABASE_URL")
		case !google || c.DevLogin:
			return c, errors.New("production needs GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET, and DEV_LOGIN off")
		case !strings.HasPrefix(c.PublicURL, "https://"):
			return c, errors.New("production needs PUBLIC_URL set to the site's https address")
		}
	}

	key, err := dataKey(c)
	if err != nil {
		return c, err
	}
	c.DataKey = key
	return c, nil
}

// dataKey returns the column-encryption key. A real database needs DATA_KEY from a secret store;
// the local one gets a key generated once and kept beside its data.
func dataKey(c Config) ([]byte, error) {
	if raw := os.Getenv("DATA_KEY"); raw != "" {
		key, err := base64.StdEncoding.DecodeString(raw)
		if err != nil || len(key) != 32 {
			return nil, errors.New("DATA_KEY must be 32 bytes, base64-encoded (openssl rand -base64 32)")
		}
		return key, nil
	}
	if c.DatabaseURL != "" {
		return nil, errors.New("DATA_KEY is required with DATABASE_URL (openssl rand -base64 32)")
	}
	path := filepath.Join(c.DataDir, "dev-data-key")
	if raw, err := os.ReadFile(path); err == nil {
		if key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw))); err == nil && len(key) == 32 {
			return key, nil
		}
		return nil, fmt.Errorf("%s is not a valid key; delete it and the local database to start over", path)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return nil, err
	}
	return key, os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(key)+"\n"), 0o600)
}

// Admin says whether an email address belongs to someone who may open the admin dashboard.
func (c Config) Admin(email string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	return email != "" && slices.Contains(c.AdminEmails, email)
}
