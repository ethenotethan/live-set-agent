// Package billing talks to Stripe: it starts a subscription checkout, opens the customer portal, and
// checks that a webhook really came from Stripe. Stripe holds the cards and the subscription state;
// this server only mirrors the status that Stripe's webhooks report.
package billing

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Settings struct {
	SecretKey     string // sk_live_... or sk_test_...
	WebhookSecret string // whsec_..., from the webhook endpoint's page in Stripe
	PriceID       string // price_..., the recurring price people subscribe to
	TrialDays     int
	Base          string // Stripe's API address; only tests change it
}

type Client struct {
	s    Settings
	http *http.Client
}

// New returns nil when Stripe is not configured, which turns billing off: everything is free.
func New(s Settings) (*Client, error) {
	if s.SecretKey == "" && s.PriceID == "" && s.WebhookSecret == "" {
		return nil, nil
	}
	if s.SecretKey == "" || s.PriceID == "" || s.WebhookSecret == "" {
		return nil, errors.New("billing needs all of STRIPE_SECRET_KEY, STRIPE_PRICE_ID and STRIPE_WEBHOOK_SECRET")
	}
	if s.Base == "" {
		s.Base = "https://api.stripe.com"
	}
	return &Client{s: s, http: &http.Client{Timeout: 20 * time.Second}}, nil
}

// Active says whether a Stripe subscription status entitles someone to use the service.
func Active(status string) bool { return status == "active" || status == "trialing" }

func (c *Client) post(ctx context.Context, path string, form url.Values, out any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.s.Base+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Authorization", "Bearer "+c.s.SecretKey)
	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("stripe: %w", err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("stripe: %w", err)
	}
	if response.StatusCode >= 300 {
		var problem struct {
			Error struct{ Message string } `json:"error"`
		}
		json.Unmarshal(raw, &problem)
		return fmt.Errorf("stripe: HTTP %d: %s", response.StatusCode, problem.Error.Message)
	}
	return json.Unmarshal(raw, out)
}

// CreateCustomer makes the Stripe customer for one of our users and returns its id.
func (c *Client) CreateCustomer(ctx context.Context, userID, email, name string) (string, error) {
	form := url.Values{"metadata[user_id]": {userID}}
	if email != "" {
		form.Set("email", email)
	}
	if name != "" {
		form.Set("name", name)
	}
	var customer struct{ ID string }
	err := c.post(ctx, "/v1/customers", form, &customer)
	return customer.ID, err
}

// Checkout starts a subscription checkout and returns the Stripe page to send the browser to.
func (c *Client) Checkout(ctx context.Context, customerID, userID, returnTo string) (string, error) {
	form := url.Values{
		"mode": {"subscription"}, "customer": {customerID}, "client_reference_id": {userID},
		"line_items[0][price]": {c.s.PriceID}, "line_items[0][quantity]": {"1"},
		"success_url": {returnTo + "/?billing=success"}, "cancel_url": {returnTo + "/?billing=cancelled"},
		"allow_promotion_codes": {"true"},
	}
	if c.s.TrialDays > 0 {
		form.Set("subscription_data[trial_period_days]", strconv.Itoa(c.s.TrialDays))
	}
	var session struct{ URL string }
	err := c.post(ctx, "/v1/checkout/sessions", form, &session)
	return session.URL, err
}

// Portal returns Stripe's page where a customer changes their card, sees invoices or cancels.
func (c *Client) Portal(ctx context.Context, customerID, returnTo string) (string, error) {
	var session struct{ URL string }
	err := c.post(ctx, "/v1/billing_portal/sessions", url.Values{"customer": {customerID}, "return_url": {returnTo + "/"}}, &session)
	return session.URL, err
}

// Event is the part of a Stripe webhook this server acts on.
type Event struct {
	Type    string `json:"type"`
	Created int64  `json:"created"`
	Data    struct {
		Object json.RawMessage `json:"object"`
	} `json:"data"`
}

// Subscription is what a customer.subscription.* event says.
type Subscription struct {
	ID        string
	Customer  string
	Status    string
	PeriodEnd time.Time // zero when Stripe did not say
}

const tolerance = 5 * time.Minute

// Verify checks a webhook's Stripe-Signature header against the body and returns the event. A
// request that fails here did not come from Stripe (or is a replay of an old one) and must be ignored.
func (c *Client) Verify(payload []byte, header string, now time.Time) (Event, error) {
	var stamp string
	var signatures []string
	for _, part := range strings.Split(header, ",") {
		key, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch key {
		case "t":
			stamp = value
		case "v1":
			signatures = append(signatures, value)
		}
	}
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || len(signatures) == 0 {
		return Event{}, errors.New("billing: the webhook has no usable signature")
	}
	if age := now.Sub(time.Unix(seconds, 0)); age > tolerance || age < -tolerance {
		return Event{}, errors.New("billing: the webhook's timestamp is too far from now")
	}
	mac := hmac.New(sha256.New, []byte(c.s.WebhookSecret))
	mac.Write([]byte(stamp + "."))
	mac.Write(payload)
	want := mac.Sum(nil)
	for _, signature := range signatures {
		if got, err := hex.DecodeString(signature); err == nil && hmac.Equal(got, want) {
			var event Event
			return event, json.Unmarshal(payload, &event)
		}
	}
	return Event{}, errors.New("billing: the webhook's signature does not match")
}

// Sign makes the header Stripe would send for a payload. Tests use it.
func Sign(secret string, payload []byte, at time.Time) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.", at.Unix())
	mac.Write(payload)
	return fmt.Sprintf("t=%d,v1=%s", at.Unix(), hex.EncodeToString(mac.Sum(nil)))
}

// ReadSubscription reads a subscription event's object.
func ReadSubscription(event Event) (Subscription, error) {
	var object struct {
		ID               string `json:"id"`
		Customer         string `json:"customer"`
		Status           string `json:"status"`
		CurrentPeriodEnd int64  `json:"current_period_end"` // older API versions
		Items            struct {
			Data []struct {
				CurrentPeriodEnd int64 `json:"current_period_end"` // newer API versions keep it per item
			} `json:"data"`
		} `json:"items"`
	}
	if err := json.Unmarshal(event.Data.Object, &object); err != nil {
		return Subscription{}, err
	}
	if object.ID == "" || object.Customer == "" {
		return Subscription{}, errors.New("billing: the subscription event names no subscription or customer")
	}
	end := object.CurrentPeriodEnd
	if end == 0 && len(object.Items.Data) > 0 {
		end = object.Items.Data[0].CurrentPeriodEnd
	}
	subscription := Subscription{ID: object.ID, Customer: object.Customer, Status: object.Status}
	if end > 0 {
		subscription.PeriodEnd = time.Unix(end, 0)
	}
	if event.Type == "customer.subscription.deleted" {
		subscription.Status = "canceled"
	}
	return subscription, nil
}
