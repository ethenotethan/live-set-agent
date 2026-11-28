-- Undoes 000006_track_harmony.
begin;
set local lock_timeout = '5s';

alter table tracks drop column camelot, drop column downbeat, drop column phrase;

commit;
