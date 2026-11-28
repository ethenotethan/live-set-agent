-- Network cameras a person has added to their account, such as a room camera at home. Each belongs
-- to one user: row-level security keeps it from everyone else. The name and address are encrypted by
-- the server, since an address says something about the owner's home network.
begin;
set local lock_timeout = '5s';

create table cameras (
  id         uuid primary key default gen_random_uuid(),
  user_id    uuid not null references users on delete cascade,
  name_enc   bytea not null,
  url_enc    bytea not null,   -- where the browser fetches the stream from, usually a bridge on the owner's own network
  created_at timestamptz not null default now()
);
create index on cameras (user_id, created_at);

alter table cameras enable row level security;
grant select, insert, delete on cameras to app_rls;
create policy own_rows on cameras for all to app_rls
  using (user_id = app_user_id()) with check (user_id = app_user_id());

commit;
