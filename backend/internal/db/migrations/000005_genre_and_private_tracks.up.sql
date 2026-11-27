-- Two additions to tracks.
--
-- genre: what kind of music it is, in a word or two, so a listener who asked for a kind of music is
-- given it.
--
-- private_to: a track made about one listener's own moment belongs to that listener alone. It never
-- joins the shared library: the policies below hide it from everyone else, so no query can return it
-- to another user, whatever the handlers do.
begin;
set local lock_timeout = '5s';

alter table tracks
  add column genre      text not null default '',
  add column private_to uuid references users on delete cascade;

drop policy read_library on tracks;
create policy read_library on tracks for select to app_rls
  using (app_user_id() is not null and (private_to is null or private_to = app_user_id()));

drop policy add_own_track on tracks;
create policy add_own_track on tracks for insert to app_rls
  with check (created_by = app_user_id() and (private_to is null or private_to = app_user_id()));

commit;
