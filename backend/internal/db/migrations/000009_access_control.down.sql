-- Undoes 000009_access_control. The role app_admin is left in place, as app_rls is: roles belong
-- to the whole database server, and another database on it may be using them.
begin;
set local lock_timeout = '5s';

drop policy admin_read on users;
drop policy admin_read on sets;
drop policy admin_read on reflections;
drop policy admin_read on tracks;
drop policy admin_read on plays;
drop policy admin_read on generations;
revoke select on users, sets, reflections, tracks, plays, generations from app_admin;
drop table user_roles, role_permissions, permissions, roles;
revoke usage on schema public from app_admin;

commit;
