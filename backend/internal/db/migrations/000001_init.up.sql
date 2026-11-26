-- Users, sign-in sessions, sets (one listening session), reflections, the shared track library and plays.
--
-- Row-level security: every request runs its queries as the role app_rls with app.user_id set to the
-- signed-in user (see db.WithUser). The policies below then limit each query to that user's rows.
-- Sign-in itself (finding a session, creating a user) runs as the connection's own role, which is why
-- app_rls has no access to auth_sessions at all.
--
-- Columns ending in _enc are encrypted by the server before they are stored (internal/secret).
begin;
set local lock_timeout = '5s'; -- give up rather than queue behind a long-running query and block everyone else

do $$ begin
  if not exists (select from pg_roles where rolname = 'app_rls') then
    create role app_rls nologin;
  end if;
  execute format('grant app_rls to %I', current_user);
end $$;

create function app_user_id() returns uuid language sql stable as
  $$ select nullif(current_setting('app.user_id', true), '')::uuid $$;

create table users (
  id           uuid primary key default gen_random_uuid(),
  subject      text not null unique,          -- "google:<sub>" or "dev:<name>"
  email_enc    bytea,
  name_enc     bytea,
  created_at   timestamptz not null default now(),
  last_seen_at timestamptz not null default now()
);

create table auth_sessions (
  token_hash bytea primary key,               -- sha-256 of the cookie; the cookie itself is never stored
  user_id    uuid not null references users on delete cascade,
  created_at timestamptz not null default now(),
  expires_at timestamptz not null
);
create index on auth_sessions (user_id);

create table sets (
  id         uuid primary key default gen_random_uuid(),
  user_id    uuid not null references users on delete cascade,
  status     text not null default 'running' check (status in ('running', 'stopped')),
  goal_enc   bytea,                           -- a preset name or the user's own sentence
  story_enc  bytea,                           -- the agent's running story of the session
  started_at timestamptz not null default now(),
  ended_at   timestamptz
);
create index on sets (user_id, started_at desc);

create table reflections (
  id         uuid primary key default gen_random_uuid(),
  set_id     uuid not null references sets on delete cascade,
  user_id    uuid not null references users on delete cascade,
  body_enc   bytea not null,                  -- what the agent saw and the track it asked for, as JSON
  cost_usd   numeric not null default 0,
  took_ms    integer not null default 0,
  used_at    timestamptz,                     -- when its track request was sent to a music provider
  created_at timestamptz not null default now()
);
create index on reflections (set_id, created_at desc);

create table tracks (                          -- the library, shared by every user
  id         uuid primary key default gen_random_uuid(),
  created_by uuid references users on delete set null,
  title      text not null,
  style      text not null default '',
  goal       text not null default '',        -- the preset it was made for, if any
  key        text not null default '',
  lyrics     text not null default '',
  asked_bpm  double precision,
  bpm        double precision,                -- measured from the audio
  first_beat double precision,
  duration   double precision,
  source     text not null,                   -- the provider's name, or "upload"
  file       text not null,                   -- file name inside the tracks folder
  created_at timestamptz not null default now()
);
create index on tracks (bpm);

create table plays (
  id         uuid primary key default gen_random_uuid(),
  set_id     uuid not null references sets on delete cascade,
  user_id    uuid not null references users on delete cascade,
  track_id   uuid not null references tracks on delete cascade,
  started_at timestamptz not null default now()
);
create index on plays (set_id, started_at desc);

alter table users         enable row level security;
alter table auth_sessions enable row level security;
alter table sets          enable row level security;
alter table reflections   enable row level security;
alter table tracks        enable row level security;
alter table plays         enable row level security;

grant usage on schema public to app_rls;
grant select, update         on users       to app_rls;
grant select, insert, update on sets        to app_rls;
grant select, insert, update on reflections to app_rls;
grant select, insert         on tracks      to app_rls;
grant select, insert         on plays       to app_rls;

create policy own_row on users for all to app_rls
  using (id = app_user_id()) with check (id = app_user_id());
create policy own_rows on sets for all to app_rls
  using (user_id = app_user_id()) with check (user_id = app_user_id());
create policy own_rows on reflections for all to app_rls
  using (user_id = app_user_id()) with check (user_id = app_user_id());
create policy own_rows on plays for all to app_rls
  using (user_id = app_user_id()) with check (user_id = app_user_id());
create policy read_library on tracks for select to app_rls
  using (app_user_id() is not null);
create policy add_own_track on tracks for insert to app_rls
  with check (created_by = app_user_id());

commit;
