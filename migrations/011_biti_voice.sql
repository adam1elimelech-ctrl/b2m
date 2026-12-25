-- ביטי's voice: short spoken clips made once with Google Cloud Text-to-Speech and kept here,
-- so the app plays her voice instead of the video's sound track.
create table if not exists biti_voice (
  id text primary key,
  kind text not null,          -- intro | guest | free | guest_limit | free_limit
  text text not null,
  voice text not null,
  audio bytea not null,
  created_at timestamptz not null default now()
);
alter table biti_voice enable row level security;
do $$ begin
  if exists (select 1 from pg_roles where rolname = 'anon') then
    revoke all on table biti_voice from anon, authenticated;
  end if;
end $$;
