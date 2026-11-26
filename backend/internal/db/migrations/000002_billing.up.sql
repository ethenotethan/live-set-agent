-- Subscriptions. Stripe is the source of truth; these columns mirror what its webhooks report.begin;
set local lock_timeout = '5s'; -- give up rather than queue behind a long-running query and block everyone else

alter table users
  add column stripe_customer_id      text unique,
  add column subscription_id         text,
  add column subscription_status     text not null default '',  -- Stripe's status: active, trialing, past_due, canceled, ...
  add column subscription_period_end timestamptz,
  add column subscription_event_at   timestamptz;               -- when Stripe made the last event applied, to ignore older ones

-- A signed-in user may read their own row but never write it: otherwise anyone could mark
-- themselves as subscribed. Billing columns are written only by the webhook, as the table owner.
revoke update on users from app_rls;

commit;
