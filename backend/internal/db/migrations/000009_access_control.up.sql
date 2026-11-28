-- Role-based access control, and the database role the admin service works as.
--
-- Who may do what is data, not configuration: a user holds roles (user_roles), a role carries
-- permissions (role_permissions), and code asks "does this user hold this permission?", never
-- "is this user an admin?". New roles and permissions are rows, added by a migration.
--
-- The admin service is a separate program. It runs its queries as the role app_admin, which may
-- read across accounts and change who holds which role, and nothing else. The listener-facing API
-- keeps running as app_rls, which can see only the signed-in user's own roles.
begin;
set local lock_timeout = '5s';

do $$ begin
  if not exists (select from pg_roles where rolname = 'app_admin') then
    create role app_admin nologin;
  end if;
  execute format('grant app_admin to %I', current_user);
end $$;

create table roles (
  name        text primary key check (name ~ '^[a-z][a-z_]*$'),
  description text not null
);

create table permissions (
  name        text primary key check (name ~ '^[a-z][a-z_.]*$'),   -- "<area>.<thing>.<action>"
  description text not null
);

create table role_permissions (
  role       text not null references roles on delete cascade,
  permission text not null references permissions on delete cascade,
  primary key (role, permission)
);

create table user_roles (
  user_id    uuid not null references users on delete cascade,
  role       text not null references roles on delete cascade,
  granted_by uuid references users on delete set null,   -- null when granted from the command line
  granted_at timestamptz not null default now(),
  primary key (user_id, role)
);
create index on user_roles (role);

insert into permissions (name, description) values
  ('admin.overview.read', 'See users, usage and cost across every account'),
  ('admin.roles.manage',  'Give roles to people and take them away');

insert into roles (name, description) values
  ('admin',   'Runs the service: sees the dashboard and decides who else may'),
  ('analyst', 'Sees the dashboard, and cannot change who has access');

insert into role_permissions (role, permission) values
  ('admin',   'admin.overview.read'),
  ('admin',   'admin.roles.manage'),
  ('analyst', 'admin.overview.read');

-- A signed-in user can see which roles they hold themselves, and what those roles allow.
alter table user_roles enable row level security;
grant select on roles, permissions, role_permissions, user_roles to app_rls;
create policy own_rows on user_roles for select to app_rls using (user_id = app_user_id());

-- The admin service: read across accounts, and manage roles.
grant usage on schema public to app_admin;
grant select on users, sets, reflections, tracks, plays, generations, roles, permissions, role_permissions to app_admin;
grant select, insert, delete on user_roles to app_admin;
create policy admin_read on users       for select to app_admin using (true);
create policy admin_read on sets        for select to app_admin using (true);
create policy admin_read on reflections for select to app_admin using (true);
create policy admin_read on tracks      for select to app_admin using (true);
create policy admin_read on plays       for select to app_admin using (true);
create policy admin_read on generations for select to app_admin using (true);
create policy admin_all  on user_roles  for all    to app_admin using (true) with check (true);

commit;
