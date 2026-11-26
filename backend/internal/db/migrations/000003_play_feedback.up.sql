-- Lets a listener say what they thought of a track they were played: 1 liked, -1 not for me.
-- The picker stops offering a listener the tracks they marked -1.
begin;
set local lock_timeout = '5s';

alter table plays add column feedback smallint not null default 0 check (feedback in (-1, 0, 1));

-- Only this one column may be changed, and row-level security already limits it to the listener's own plays.
grant update (feedback) on plays to app_rls;

commit;
