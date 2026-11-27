-- Undoes 000005_genre_and_private_tracks. Private tracks are deleted first: with the column gone
-- nothing would mark them as private, and they would become part of the shared library.
begin;
set local lock_timeout = '5s';

delete from tracks where private_to is not null;

drop policy read_library on tracks;
create policy read_library on tracks for select to app_rls
  using (app_user_id() is not null);

drop policy add_own_track on tracks;
create policy add_own_track on tracks for insert to app_rls
  with check (created_by = app_user_id());

alter table tracks drop column genre, drop column private_to;

commit;
