-- Undoes 000003_play_feedback.
begin;
set local lock_timeout = '5s';

revoke update (feedback) on plays from app_rls;
alter table plays drop column feedback;

commit;
