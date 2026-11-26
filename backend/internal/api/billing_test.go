package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ethenotethan/live-set-agent/backend/internal/billing"
)

// fakeStripe answers the three calls the server makes and remembers what it was sent.
type fakeStripe struct {
	server *httptest.Server
	forms  map[string]url.Values
}

func newFakeStripe(t *testing.T) *fakeStripe {
	f := &fakeStripe{forms: map[string]url.Values{}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk_test_123" {
			t.Errorf("stripe call without the key: %s", r.URL.Path)
		}
		r.ParseForm()
		f.forms[r.URL.Path] = r.PostForm
		switch r.URL.Path {
		case "/v1/customers":
			fmt.Fprint(w, `{"id":"cus_alice"}`)
		case "/v1/checkout/sessions":
			fmt.Fprint(w, `{"id":"cs_1","url":"https://checkout.stripe.test/pay/cs_1"}`)
		case "/v1/billing_portal/sessions":
			fmt.Fprint(w, `{"url":"https://billing.stripe.test/session/1"}`)
		default:
			http.Error(w, `{"error":{"message":"no such route"}}`, 404)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func TestSubscriptionGatesSetsAndFollowsWebhooks(t *testing.T) {
	stripe := newFakeStripe(t)
	payments, err := billing.New(billing.Settings{SecretKey: "sk_test_123", WebhookSecret: "whsec_test", PriceID: "price_monthly", TrialDays: 7, Base: stripe.server.URL})
	if err != nil {
		t.Fatal(err)
	}
	h := start(t, payments)
	ctx := context.Background()
	alice, aliceCookie := h.user("alice")
	_, bobCookie := h.user("bob")

	webhook := func(signature string, event map[string]any) int {
		payload, _ := json.Marshal(event)
		if signature == "" {
			signature = billing.Sign("whsec_test", payload, time.Now())
		}
		request, _ := http.NewRequest("POST", h.server.URL+"/api/billing/webhook", bytes.NewReader(payload))
		request.Header.Set("Stripe-Signature", signature)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		return response.StatusCode
	}
	subscription := func(kind, status string, created int64) map[string]any {
		return map[string]any{"type": "customer.subscription." + kind, "created": created, "data": map[string]any{"object": map[string]any{
			"id": "sub_1", "customer": "cus_alice", "status": status,
			"items": map[string]any{"data": []any{map[string]any{"current_period_end": time.Now().Add(30 * 24 * time.Hour).Unix()}}}}}}
	}
	status := func(cookie *http.Cookie) string {
		_, me := h.call(cookie, "GET", "/api/me", nil)
		return me["subscription_status"].(string)
	}
	now := time.Now().Unix()

	// Without a subscription, a set cannot start, and there is nothing to manage.
	if code, body := h.call(aliceCookie, "POST", "/api/sets", map[string]string{"goal": "dance"}); code != 402 || body["need"] != "subscription" {
		t.Fatalf("unsubscribed start: %d %v", code, body)
	}
	if code, _ := h.call(aliceCookie, "POST", "/api/billing/portal", nil); code != 409 {
		t.Fatalf("portal with no customer: %d", code)
	}

	// Checkout creates the Stripe customer once and returns Stripe's page.
	code, checkout := h.call(aliceCookie, "POST", "/api/billing/checkout", nil)
	if code != 200 || checkout["url"] != "https://checkout.stripe.test/pay/cs_1" {
		t.Fatalf("checkout: %d %v", code, checkout)
	}
	sent := stripe.forms["/v1/checkout/sessions"]
	if sent.Get("mode") != "subscription" || sent.Get("customer") != "cus_alice" || sent.Get("line_items[0][price]") != "price_monthly" ||
		sent.Get("client_reference_id") != alice || sent.Get("subscription_data[trial_period_days]") != "7" || !strings.HasPrefix(sent.Get("success_url"), "http://test/") {
		t.Fatalf("checkout sent %v", sent)
	}
	if stripe.forms["/v1/customers"].Get("metadata[user_id]") != alice {
		t.Fatalf("customer sent %v", stripe.forms["/v1/customers"])
	}
	delete(stripe.forms, "/v1/customers")
	h.call(aliceCookie, "POST", "/api/billing/checkout", nil)
	if _, again := stripe.forms["/v1/customers"]; again {
		t.Fatal("a second checkout created a second Stripe customer")
	}

	// A webhook that Stripe did not sign changes nothing.
	for name, signature := range map[string]string{
		"wrong secret": billing.Sign("whsec_other", mustJSON(subscription("updated", "active", now)), time.Now()),
		"old":          billing.Sign("whsec_test", mustJSON(subscription("updated", "active", now)), time.Now().Add(-10*time.Minute)),
		"garbage":      "t=1,v1=zz",
	} {
		if code := webhook(signature, subscription("updated", "active", now)); code != 400 {
			t.Fatalf("%s signature: %d", name, code)
		}
	}
	if status(aliceCookie) != "" {
		t.Fatalf("an unsigned webhook subscribed alice: %q", status(aliceCookie))
	}

	// A signed one does, for Alice only, and she can then start a set and open the portal.
	if code := webhook("", subscription("created", "trialing", now)); code != 204 {
		t.Fatalf("signed webhook: %d", code)
	}
	if status(aliceCookie) != "trialing" || status(bobCookie) != "" {
		t.Fatalf("after the webhook: alice %q, bob %q", status(aliceCookie), status(bobCookie))
	}
	code, started := h.call(aliceCookie, "POST", "/api/sets", map[string]string{"goal": "dance"})
	if code != 201 {
		t.Fatalf("subscribed start: %d %v", code, started)
	}
	if code, _ := h.call(bobCookie, "POST", "/api/sets", nil); code != 402 {
		t.Fatalf("bob started a set on alice's subscription: %d", code)
	}
	if code, portal := h.call(aliceCookie, "POST", "/api/billing/portal", nil); code != 200 || portal["url"] != "https://billing.stripe.test/session/1" {
		t.Fatalf("portal: %d %v", code, portal)
	}

	// An older event arriving late does not overwrite a newer one.
	webhook("", subscription("updated", "active", now+20))
	webhook("", subscription("updated", "past_due", now+10))
	if status(aliceCookie) != "active" {
		t.Fatalf("an out-of-order event won: %q", status(aliceCookie))
	}

	// Cancelling stops the paid work, even inside a running set.
	webhook("", subscription("deleted", "active", now+30))
	if status(aliceCookie) != "canceled" {
		t.Fatalf("after cancelling: %q", status(aliceCookie))
	}
	if code, _ := h.call(aliceCookie, "POST", "/api/sets/"+started["id"].(string)+"/reflections", map[string]any{"digest": "x"}); code != 402 {
		t.Fatalf("reflection after cancelling: %d", code)
	}

	// An account with a live subscription cannot be deleted out from under it; a cancelled one can.
	webhook("", subscription("updated", "active", now+40))
	if code, _ := h.call(aliceCookie, "DELETE", "/api/account", nil); code != 409 {
		t.Fatalf("deleted an account with a live subscription: %d", code)
	}
	webhook("", subscription("deleted", "active", now+50))

	// Nobody can mark themselves subscribed through the database either.
	err = h.db.WithUser(ctx, alice, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update users set subscription_status = 'active' where id = app_user_id()`)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("a user changed their own subscription: %v", err)
	}
}

func mustJSON(value any) []byte {
	raw, _ := json.Marshal(value)
	return raw
}

func TestBillingNeedsAllThreeSettings(t *testing.T) {
	if client, err := billing.New(billing.Settings{}); client != nil || err != nil {
		t.Fatalf("no settings should mean billing is off: %v %v", client, err)
	}
	if _, err := billing.New(billing.Settings{SecretKey: "sk_test_123"}); err == nil {
		t.Fatal("a key with no price or webhook secret should be refused")
	}
}
