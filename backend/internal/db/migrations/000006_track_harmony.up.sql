-- What the mixer needs to mix like a DJ: each track's key on the Camelot wheel, where its bars
-- begin, and where its eight-bar phrases begin. All three are measured from the audio.
begin;
set local lock_timeout = '5s';

alter table tracks
  add column camelot  text not null default '',  -- for example "8A"; "" until measured, or when the track has no clear key
  add column downbeat double precision,          -- seconds to the first beat of the first full bar
  add column phrase   double precision;          -- seconds to the start of the first eight-bar phrase

commit;
