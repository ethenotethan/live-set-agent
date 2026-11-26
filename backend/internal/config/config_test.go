package config

import (
	"os"
	"testing"
)

func TestDotEnvFillsInWhatTheEnvironmentLacks(t *testing.T) {
	t.Chdir(t.TempDir())
	os.WriteFile(".env", []byte("# a comment\nGOOGLE_CLIENT_ID=from-file   # trailing note\nGOOGLE_CLIENT_SECRET=\"quoted secret\"\nPORT=9999\nEMPTY=\nnot a setting\n"), 0o600)
	t.Setenv("PORT", "8123")          // already set: the file must not override it
	t.Setenv("DATA_DIR", t.TempDir()) // keep the dev key out of the repository
	for _, key := range []string{"GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_SECRET", "EMPTY"} {
		os.Unsetenv(key)
		t.Cleanup(func() { os.Unsetenv(key) })
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GoogleClientID != "from-file" || cfg.GoogleClientSecret != "quoted secret" {
		t.Errorf("from the file: id %q, secret %q", cfg.GoogleClientID, cfg.GoogleClientSecret)
	}
	if cfg.Addr != "127.0.0.1:8123" {
		t.Errorf("the file overrode the environment: %s", cfg.Addr)
	}
	if cfg.DevLogin {
		t.Error("the dev login stayed on with Google configured")
	}
	if _, set := os.LookupEnv("EMPTY"); set {
		t.Error("an empty value was set")
	}
}

func TestProductionRefusesLocalConveniences(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("ENV", "production")
	t.Setenv("DATA_KEY", "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE=")
	for _, key := range []string{"DATABASE_URL", "GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_SECRET", "PUBLIC_URL", "DEV_LOGIN"} {
		t.Setenv(key, "")
	}
	if _, err := Load(); err == nil {
		t.Fatal("production started with no database")
	}
	t.Setenv("DATABASE_URL", "postgres://app@db/app")
	t.Setenv("DEV_LOGIN", "1")
	if _, err := Load(); err == nil {
		t.Fatal("production started with the dev login and no Google sign-in")
	}
	t.Setenv("DEV_LOGIN", "")
	t.Setenv("GOOGLE_CLIENT_ID", "id")
	t.Setenv("GOOGLE_CLIENT_SECRET", "secret")
	if _, err := Load(); err == nil {
		t.Fatal("production started without an https PUBLIC_URL")
	}
	t.Setenv("PUBLIC_URL", "https://example.com")
	if cfg, err := Load(); err != nil || !cfg.Production || cfg.DevLogin {
		t.Fatalf("a complete production config was refused: %v", err)
	}
}
