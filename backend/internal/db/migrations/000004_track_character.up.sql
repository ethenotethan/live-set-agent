-- What a track is like, so the picker can match on more than tempo: how energetic it is, its mood in
-- a few words, and whether it has singing. Tracks added before this, and uploads that do not say,
-- stay unknown.
begin;
set local lock_timeout = '5s';

alter table tracks
  add column energy       text not null default '' check (energy in ('', 'low', 'medium', 'high')),
  add column mood         text not null default '',
  add column instrumental boolean;  -- null when it is not known whether the track has vocals

commit;
