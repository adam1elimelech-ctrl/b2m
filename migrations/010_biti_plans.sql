-- ביטי limits: guests 2 a day, registered 7 a day, B2ME Pro (49 ₪/month, the existing subscription) for more.
-- AI spend meter: every Claude call is priced from its usage and counted per day, so the monthly cap holds.

alter table residents add column if not exists pro_interest_at timestamptz;

create table if not exists biti_guest_usage (
  key text not null,
  day date not null,
  messages int not null default 0,
  primary key (key, day)
);

create table if not exists ai_spend (
  day date not null,
  kind text not null,
  calls int not null default 0,
  in_tokens bigint not null default 0,
  out_tokens bigint not null default 0,
  searches int not null default 0,
  usd numeric(12,6) not null default 0,
  primary key (day, kind)
);

update settings set value = value || '{"guest_daily": 2, "free_daily": 7, "pro_daily": 80}'::jsonb where key = 'biti';
insert into settings (key, value) values
  ('ai_budget', '{"monthly_usd": 24, "background_usd": 13, "in_per_m": 2, "out_per_m": 10, "search_each": 0.01}')
on conflict (key) do nothing;
update settings set value = value || '{"themes_per_night": 2}'::jsonb where key = 'news' and not (value ? 'themes_per_night');

alter table biti_guest_usage enable row level security;
alter table ai_spend enable row level security;
do $$ begin
  if exists (select 1 from pg_roles where rolname = 'anon') then
    revoke all on table biti_guest_usage, ai_spend from anon, authenticated;
  end if;
end $$;
