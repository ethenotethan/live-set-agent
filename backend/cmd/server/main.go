// The Live Set Agent server: sign-in, sets, reflections, the track library and the built frontend.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/ethenotethan/live-set-agent/backend/internal/admin"
	"github.com/ethenotethan/live-set-agent/backend/internal/api"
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

func main() {
	var err error
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		err = migrate(os.Args[2:])
	} else {
		err = run()
	}
	if err != nil {
		log.Fatal(err)
	}
}

const migrateUsage = `usage: server migrate <command>

  up            apply every migration that has not run yet
  down [N]      undo the last N migrations (default 1)
  version       print which migration the database is at
  force V       record the schema as being at V without running anything,
                after repairing a migration that failed half-way

The database is the one in DATABASE_URL.`

// migrate changes the schema. It is run as a release step, before a new version takes traffic, and
// needs nothing but the database address.
func migrate(args []string) error {
	url := os.Getenv("DATABASE_URL")
	if len(args) == 0 || url == "" {
		return errors.New(migrateUsage)
	}
	number := func(fallback int) (int, error) {
		if len(args) < 2 {
			if fallback < 0 {
				return 0, errors.New(migrateUsage)
			}
			return fallback, nil
		}
		return strconv.Atoi(args[1])
	}
	var err error
	switch args[0] {
	case "up":
		err = db.Up(url)
	case "down":
		var steps int
		if steps, err = number(1); err == nil {
			err = db.Down(url, steps)
		}
	case "force":
		var version int
		if version, err = number(-1); err == nil {
			err = db.Force(url, version)
		}
	case "version":
	default:
		return errors.New(migrateUsage)
	}
	if err != nil {
		return err
	}
	version, dirty, err := db.Version(url)
	if err != nil {
		return err
	}
	latest, _ := db.Latest()
	state := ""
	if dirty {
		state = " (a migration failed half-way)"
	}
	log.Printf("schema is at migration %d of %d%s", version, latest, state)
	return nil
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	url := cfg.DatabaseURL
	if url == "" { // no database given: run a private one out of the data folder
		log.Print("DATABASE_URL is not set; starting a local Postgres under ", cfg.DataDir)
		local, stopLocal, err := db.StartEmbedded(filepath.Join(cfg.DataDir, "postgres"))
		if err != nil {
			return err
		}
		defer stopLocal()
		url = local
		// Other programs on this machine (the admin tool) find the local database through this note.
		note := filepath.Join(cfg.DataDir, "postgres.url")
		if err := os.WriteFile(note, []byte(local+"\n"), 0o600); err != nil {
			return err
		}
		defer os.Remove(note)
	}
	// A hosted server never changes the schema as it starts: that is the release step's job
	// (`server migrate up`), and here it only confirms the schema is the one it was built for.
	// On your own machine there is no release step, so it migrates for you.
	if cfg.Production {
		err = db.Check(url)
	} else {
		err = db.Up(url)
	}
	if err != nil {
		return err
	}
	database, err := db.Open(ctx, url)
	if err != nil {
		return err
	}
	defer database.Close()

	box, err := secret.New(cfg.DataKey)
	if err != nil {
		return err
	}
	files, err := blob.Open(blob.Settings{Dir: cfg.TracksDir, Endpoint: cfg.S3Endpoint, Bucket: cfg.S3Bucket,
		AccessKey: cfg.S3AccessKey, SecretKey: cfg.S3SecretKey, Region: cfg.S3Region})
	if err != nil {
		return err
	}
	log.Print("track storage: ", files.Name())
	server := &api.Server{Cfg: cfg, DB: database, Box: box, Auth: auth.New(cfg, database, box), Library: library.New(files)}

	engine, err := reflect.Select(reflect.Settings{Choice: cfg.Inference, BaseURL: cfg.InferenceBaseURL, APIKey: cfg.InferenceAPIKey,
		Model: cfg.InferenceModel, PriceIn: cfg.InferencePriceIn, PriceOut: cfg.InferencePriceOut})
	if err != nil {
		return err
	}
	if engine != nil { // a nil pointer inside an interface is not nil, so assign only when there is one
		server.Engine = engine
		log.Print("inference engine: ", engine.Name())
	} else {
		log.Print("inference engine: none (set INFERENCE_BASE_URL and INFERENCE_MODEL)")
	}
	provider, err := music.Select(music.Settings{Choice: cfg.MusicProvider, GeminiAPIKey: cfg.GeminiAPIKey})
	if err != nil {
		return err
	}
	if provider != nil {
		server.Provider = provider
		log.Print("music provider: ", provider.Name())
	} else {
		log.Print("music provider: none (the library plays what it already holds)")
	}

	payments, err := billing.New(billing.Settings{SecretKey: cfg.StripeSecretKey, WebhookSecret: cfg.StripeWebhookSecret,
		PriceID: cfg.StripePriceID, TrialDays: cfg.StripeTrialDays})
	if err != nil {
		return err
	}
	if payments != nil {
		server.Billing = payments
		log.Print("billing: Stripe subscriptions are required to start a set")
	} else {
		log.Print("billing: off (set the STRIPE_ values to charge)")
	}

	go server.Backfill(ctx)

	// Tracks being made here when the server is told to stop get time to finish; what does not
	// finish goes back in the queue for another server.
	worked := make(chan struct{})
	go func() {
		defer close(worked)
		server.Work(ctx, cfg.Workers, 2*time.Second, 4*time.Minute)
	}()
	log.Printf("generation workers: %d", cfg.Workers)

	handler := server.Handler()
	if !cfg.Production {
		// On a hosted server the admin service is a separate program with its own address (cmd/admin).
		// On your own machine it is served from here too, so there is one thing to start.
		adminService := &admin.Service{Cfg: cfg, DB: database, Box: box, Auth: server.Auth}
		both := http.NewServeMux()
		both.Handle("/admin-api/", adminService.Handler())
		both.Handle("/", handler)
		handler = both
	}
	httpServer := &http.Server{Addr: cfg.Addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		httpServer.Shutdown(shutdown)
	}()
	log.Print("listening on ", cfg.PublicURL)
	if err := httpServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-worked
	return nil
}
