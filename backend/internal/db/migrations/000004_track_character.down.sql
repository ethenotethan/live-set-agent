-- Undoes 000004_track_character.
begin;
set local lock_timeout = '5s';

alter table tracks drop column energy, drop column mood, drop column instrumental;

commit;
