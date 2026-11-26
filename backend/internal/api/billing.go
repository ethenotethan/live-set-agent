package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ethenotethan/live-set-agent/backend/internal/auth"
	"github.com/ethenotethan/live-set-agent/backend/internal/billing"
)

var errNotSubscribed = errors.New("not subscribed")

// subscribed says whether the user may use paid features. With billing off, everyone may.
func (s *Server) subscribed(ctx context.Context, tx pgx.Tx) error {
	if s.Billing == nil {
		return nil
	}
	var status string
	if err := tx.QueryRow(ctx, `select subscription_status from users where id = app_user_id()`).Scan(&status); err != nil {
		return err
	}
	if !billing.Active(status) {
		return errNotSubscribed
	}
	return nil
}

func needsSubscription(w http.ResponseWriter) {
	reply(w, http.StatusPaymentRequired, map[string]string{"error": "Subscribe to start a set.", "need": "subscription"})
}

// customer returns the user's Stripe customer id, creating the customer the first time.
func (s *Server) customer(ctx context.Context, userID string, create bool) (string, error) {
	var id *string
	var emailEnc, nameEnc []byte
	err := s.DB.WithUser(ctx, userID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select stripe_customer_id, email_enc, name_enc from users where id = app_user_id()`).Scan(&id, &emailEnc, &nameEnc)
	})
	if err != nil {
		return "", err
	}
	if id != nil || !create {
		if id == nil {
			return "", nil
		}
		return *id, nil
	}
	email, _ := s.Box.OpenString("users.email", emailEnc)
	name, _ := s.Box.OpenString("users.name", nameEnc)
	made, err := s.Billing.CreateCustomer(ctx, userID, email, name)
	if err != nil {
		return "", err
	}
	// Written as the table owner: signed-in users cannot change their own billing columns.
	var kept string
	err = s.DB.Pool.QueryRow(ctx, `update users set stripe_customer_id = coalesce(stripe_customer_id, $2) where id = $1::uuid
		returning stripe_customer_id`, userID, made).Scan(&kept)
	return kept, err
}

// checkout sends the browser to Stripe to subscribe.
func (s *Server) checkout(w http.ResponseWriter, r *http.Request) {
	s.billingLink(w, r, true, func(ctx context.Context, customer string) (string, error) {
		return s.Billing.Checkout(ctx, customer, auth.UserID(ctx), s.Cfg.PublicURL)
	})
}

// portal sends the browser to Stripe to change a card, see invoices or cancel.
func (s *Server) portal(w http.ResponseWriter, r *http.Request) {
	s.billingLink(w, r, false, func(ctx context.Context, customer string) (string, error) {
		return s.Billing.Portal(ctx, customer, s.Cfg.PublicURL)
	})
}

func (s *Server) billingLink(w http.ResponseWriter, r *http.Request, create bool, link func(context.Context, string) (string, error)) {
	ctx := r.Context()
	if s.Billing == nil {
		fail(w, http.StatusNotFound, "Billing is not set up on this server.")
		return
	}
	customer, err := s.customer(ctx, auth.UserID(ctx), create)
	if err == nil && customer == "" {
		fail(w, http.StatusConflict, "There is no subscription to manage yet.")
		return
	}
	var address string
	if err == nil {
		address, err = link(ctx, customer)
	}
	if err != nil {
		log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
		fail(w, http.StatusBadGateway, "The payment service is not answering. Try again in a moment.")
		return
	}
	reply(w, http.StatusOK, map[string]string{"url": address})
}

// webhook is called by Stripe, not by a browser: there is no session, and the signature is the proof.
func (s *Server) webhook(w http.ResponseWriter, r *http.Request) {
	if s.Billing == nil {
		fail(w, http.StatusNotFound, "Billing is not set up on this server.")
		return
	}
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "That request is too large.")
		return
	}
	event, err := s.Billing.Verify(payload, r.Header.Get("Stripe-Signature"), time.Now())
	if err != nil {
		fail(w, http.StatusBadRequest, "The signature did not verify.")
		return
	}
	ctx := r.Context()
	switch event.Type {
	case "checkout.session.completed":
		var session struct {
			Customer string `json:"customer"`
			UserID   string `json:"client_reference_id"`
		}
		if json.Unmarshal(event.Data.Object, &session) == nil && session.Customer != "" && session.UserID != "" {
			_, err = s.DB.Pool.Exec(ctx, `update users set stripe_customer_id = $2 where id::text = $1 and stripe_customer_id is null`, session.UserID, session.Customer)
		}
	case "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted":
		var subscription billing.Subscription
		if subscription, err = billing.ReadSubscription(event); err == nil {
			var end *time.Time
			if !subscription.PeriodEnd.IsZero() {
				end = &subscription.PeriodEnd
			}
			// Stripe may deliver events out of order; an older one must not overwrite a newer one.
			_, err = s.DB.Pool.Exec(ctx, `update users set subscription_id = $2, subscription_status = $3, subscription_period_end = $4,
				subscription_event_at = to_timestamp($5) where stripe_customer_id = $1
				and (subscription_event_at is null or subscription_event_at <= to_timestamp($5))`,
				subscription.Customer, subscription.ID, subscription.Status, end, event.Created)
		}
	}
	if err != nil {
		log.Printf("webhook %s: %v", event.Type, err)
		fail(w, http.StatusInternalServerError, "The event could not be applied.") // Stripe retries on a 5xx
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
