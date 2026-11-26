-- Undoes 000001_init: removes every table and the helper function.
--
-- The role app_rls is left in place. Roles belong to the whole database server, not to one
-- database, so another database on the same server may be using it.
begin;
set local lock_timeout = '5s';

drop table if exists plays, tracks, reflections, sets, auth_sessions, users;
drop function if exists app_user_id();
revoke usage on schema public from app_rls;

commit;
