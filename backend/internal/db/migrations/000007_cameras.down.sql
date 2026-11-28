-- Undoes 000007_cameras.
begin;
set local lock_timeout = '5s';

drop table cameras;

commit;
