// Command admin is the admin service, and the tool that decides who may use it.
//
//	admin                         serve the admin API
//	admin grant  <who> <role>     give someone a role (who: an email address, a user id, or dev:local)
//	admin revoke <who> <role>     take it away
//	admin roles                   list who holds which role
//
// The first admin is always made from the command line: there is nobody yet to grant it in the app.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ethenotethan/live-set-agent/backend/internal/access"
	"github.com/ethenotethan/live-set-agent/backend/internal/admin"
	"github.com/ethenotethan/live-set-agent/backend/internal/auth"
	"github.com/ethenotethan/live-set-agent/backend/internal/config"
	"github.com/ethenotethan/live-set-agent/backend/internal/db"
	"github.com/ethenotethan/live-set-agent/backend/internal/secret"
)

const usage = "usage: admin [grant <email-or-user-id> <role> | revoke <email-or-user-id> <role> | roles]"

func main() {
	log.SetFlags(0)
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(args []string) error {
	cfg, err := config.LoadService()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	url := cfg.DatabaseURL
	if url == "" {
		// On your own machine the API server runs a private Postgres and notes where it is listening.
		raw, err := os.ReadFile(filepath.Join(cfg.DataDir, "postgres.url"))
		if err != nil {
			return errors.New("DATABASE_URL is not set, and no local server is running to borrow a database from: start the API server first")
		}
		url = strings.TrimSpace(string(raw))
	}
	if err := db.Check(url); err != nil {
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

	if len(args) == 0 {
		return serve(ctx, cfg, database, box)
	}
	switch {
	case args[0] == "roles" && len(args) == 1:
		return list(ctx, database, box)
	case (args[0] == "grant" || args[0] == "revoke") && len(args) == 3:
		userID, label, err := find(ctx, database, box, args[1])
		if err != nil {
			return err
		}
		if args[0] == "grant" {
			if err := access.Grant(ctx, database.Pool, userID, args[2], ""); err != nil {
				return err
			}
			log.Printf("%s now holds the role %q", label, args[2])
			return nil
		}
		held, err := access.Revoke(ctx, database.Pool, userID, args[2])
		if err != nil {
			return err
		}
		if !held {
			return fmt.Errorf("%s did not hold the role %q", label, args[2])
		}
		log.Printf("%s no longer holds the role %q", label, args[2])
		return nil
	}
	return errors.New(usage)
}

func serve(ctx context.Context, cfg config.Config, database *db.DB, box *secret.Box) error {
	addr := cfg.Addr
	if os.Getenv("ADDR") == "" && os.Getenv("PORT") == "" {
		addr = "127.0.0.1:8780" // beside the API's 8770 on your own machine
	}
	service := &admin.Service{Cfg: cfg, DB: database, Box: box, Auth: auth.New(cfg, database, box)}
	server := &http.Server{Addr: addr, Handler: service.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		server.Shutdown(shutdown)
	}()
	log.Print("admin service listening on ", addr)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// find resolves an email address or a user id to an account. Addresses are stored encrypted, so an
// address is found by opening each one; there are few enough accounts for that.
func find(ctx context.Context, database *db.DB, box *secret.Box, who string) (id, label string, err error) {
	if !strings.Contains(who, "@") {
		err := database.Pool.QueryRow(ctx, `select id::text from users where id::text = $1 or subject = $1`, who).Scan(&id)
		if err != nil {
			return "", "", fmt.Errorf("there is no account with the id or subject %q", who)
		}
		return id, "account " + id, nil
	}
	rows, err := database.Pool.Query(ctx, `select id::text, email_enc from users`)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	for rows.Next() {
		var candidate string
		var sealed []byte
		if err := rows.Scan(&candidate, &sealed); err != nil {
			return "", "", err
		}
		if email, err := box.OpenString("users.email", sealed); err == nil && strings.EqualFold(strings.TrimSpace(email), strings.TrimSpace(who)) {
			return candidate, email, nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", err
	}
	return "", "", fmt.Errorf("nobody has signed in as %s yet: they need to sign in to the app once before they can be given a role", who)
}

func list(ctx context.Context, database *db.DB, box *secret.Box) error {
	rows, err := database.Pool.Query(ctx, `select ur.role, u.id::text, u.email_enc, ur.granted_at, ur.granted_by is null
		from user_roles ur join users u on u.id = ur.user_id order by ur.role, ur.granted_at`)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var role, id string
		var sealed []byte
		var at time.Time
		var byHand bool
		if err := rows.Scan(&role, &id, &sealed, &at, &byHand); err != nil {
			return err
		}
		email, _ := box.OpenString("users.email", sealed)
		how := "granted in the app"
		if byHand {
			how = "granted from the command line"
		}
		fmt.Printf("%-8s %-36s %s  (%s, %s)\n", role, id, email, at.Format("2006-01-02"), how)
		count++
	}
	if count == 0 {
		fmt.Println("Nobody holds a role yet. Give yourself one with: admin grant <your email> admin")
	}
	return rows.Err()
}
