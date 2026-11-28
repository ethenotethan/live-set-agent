-- Undoes 000008_generations.
begin;
set local lock_timeout = '5s';

alter table sets drop column reflecting_until;
drop table generations;

commit;
