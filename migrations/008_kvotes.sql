-- How the Knesset plenum voted on bills, for the "representation gap" (Knesset vs B2ME residents).
create table if not exists knesset_votes (
  vote_id bigint primary key,
  item_id bigint not null references civic_items on delete cascade,
  vote_at timestamptz,
  title text,
  subject text,
  method text,
  for_desc text,
  against_desc text,
  for_count int not null default 0,
  against_count int not null default 0,
  abstain_count int not null default 0,
  fetched_at timestamptz not null default now()
);
create index if not exists knesset_votes_item on knesset_votes (item_id, vote_at desc);
alter table civic_items add column if not exists kvotes_checked_at timestamptz;
alter table knesset_votes enable row level security;
do $$ begin
  if exists (select 1 from pg_roles where rolname = 'anon') then
    revoke all on table knesset_votes from anon, authenticated;
  end if;
end $$;
