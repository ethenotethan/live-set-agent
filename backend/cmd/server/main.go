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
	"syscall"
	"time"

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
	if err := run(); err != nil {
		log.Fatal(err)
	}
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
	}
	database, err := db.Open(ctx, url)
	if err != nil {
		return err
	}
	defer database.Close()
	if err := database.Migrate(ctx); err != nil {
		return err
	}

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

	httpServer := &http.Server{Addr: cfg.Addr, Handler: server.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		httpServer.Shutdown(shutdown)
	}()
	log.Print("listening on ", cfg.PublicURL)
	if err := httpServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
