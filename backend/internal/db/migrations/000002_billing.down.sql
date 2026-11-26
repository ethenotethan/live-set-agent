-- Undoes 000002_billing: removes the subscription columns and gives signed-in users back the write
-- access to their own row that 000001_init granted.
begin;
set local lock_timeout = '5s';

alter table users
  drop column stripe_customer_id,
  drop column subscription_id,
  drop column subscription_status,
  drop column subscription_period_end,
  drop column subscription_event_at;

grant update on users to app_rls;

commit;
