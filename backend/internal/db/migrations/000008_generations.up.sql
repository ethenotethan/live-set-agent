-- State that used to live in one server's memory, moved here so that any number of servers can share
-- it: the tracks being generated, and the mark that says a check-in is already running for a set.
begin;
set local lock_timeout = '5s';

-- One row per track a music provider has been asked to make. Any server can see how it is going,
-- and any server can do the work: a row is claimed with a lease, and if the server holding it dies
-- the lease runs out and another picks it up.
create table generations (
  id            uuid primary key default gen_random_uuid(),
  set_id        uuid not null references sets on delete cascade,
  user_id       uuid not null references users on delete cascade,
  reflection_id uuid not null unique references reflections on delete cascade,  -- a check-in is turned into at most one track
  title         text not null,
  request_enc   bytea not null,            -- what to ask the provider for; it can hold lyrics about a person
  status        text not null default 'queued' check (status in ('queued', 'running', 'ready', 'failed')),
  attempts      integer not null default 0,
  leased_until  timestamptz,               -- while running: when another server may take over
  track_id      uuid references tracks on delete set null,
  error         text not null default '',
  created_at    timestamptz not null default now(),
  finished_at   timestamptz,
  delivered_at  timestamptz                -- when the listener's browser was told the outcome
);
create index on generations (set_id, created_at desc);
create index on generations (status, created_at) where status in ('queued', 'running');

alter table generations enable row level security;
grant select, insert on generations to app_rls;
grant update (delivered_at) on generations to app_rls;
create policy own_rows on generations for all to app_rls
  using (user_id = app_user_id()) with check (user_id = app_user_id());

-- While a check-in is running for a set, no other may start. The mark expires by itself, so a server
-- that dies mid-check-in does not lock the set for good.
alter table sets add column reflecting_until timestamptz;

commit;
