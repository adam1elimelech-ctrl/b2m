-- City and national layer: Knesset bills, government decisions, budgets and city topics,
-- residents' votes on them, and the open discussion under every topic.

alter table residents add column if not exists last_name text;
alter table residents add column if not exists city text not null default 'ירושלים';

-- civic_items: one row per public topic. kind: bill | gov | budget | city.
-- color: green (open) | orange (final moments before the decisive vote) | red (locked: passed / decided / money moved) | gray (stopped, merged).
create table if not exists civic_items (
  id bigserial primary key,
  kind text not null check (kind in ('bill','gov','budget','city')),
  source text not null,                    -- knesset | radar | admin
  external_id text,                        -- e.g. Knesset bill Id
  knesset int,                             -- Knesset number for bills
  title text not null,
  summary text,                            -- short neutral summary
  outcome text,                            -- what was decided / passed (shown when red)
  status_code int,
  status_label text,
  stage smallint,                          -- 0..4 for the progress line
  color text not null default 'green' check (color in ('green','orange','red','gray')),
  category text,
  subtype text,                            -- private / government / committee bill, ministry, etc.
  city text,                               -- null = national
  amount_ils bigint,                       -- budgets
  source_url text,
  sources jsonb not null default '[]',     -- [{title,url}] for radar items
  published boolean not null default true, -- radar drafts wait for an admin
  reopened_note text,                      -- admin re-opened a locked law for discussion
  is_continuation boolean not null default false,
  decided_at timestamptz,
  source_updated_at timestamptz,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  unique (source, external_id)
);
create index if not exists civic_items_list on civic_items (kind, published, color, source_updated_at desc);
create index if not exists civic_items_city on civic_items (city) where city is not null;
create index if not exists civic_items_title_trgm on civic_items using gin (to_tsvector('simple', title));

create table if not exists civic_votes (
  item_id bigint not null references civic_items on delete cascade,
  resident_id uuid not null references residents on delete cascade,
  value smallint not null check (value in (-1, 0, 1)),  -- נגד / נמנע / בעד
  level smallint not null default 1,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  primary key (item_id, resident_id)
);

-- comments: target is 'item:<id>' or 'issue:<id>'. Only the first name and the city are stored
-- next to the text, so the public view can never reveal a surname or a neighbourhood.
create table if not exists comments (
  id bigserial primary key,
  target text not null,
  resident_id uuid references residents on delete set null,
  first_name text not null,
  city text not null,
  body text not null,
  reports int not null default 0,
  hidden boolean not null default false,
  hidden_reason text,
  created_at timestamptz not null default now()
);
create index if not exists comments_target on comments (target, created_at);

create table if not exists comment_reports (
  comment_id bigint not null references comments on delete cascade,
  resident_id uuid not null references residents on delete cascade,
  created_at timestamptz not null default now(),
  primary key (comment_id, resident_id)
);

create table if not exists sync_runs (
  id bigserial primary key,
  job text not null,                       -- knesset | radar
  started_at timestamptz not null default now(),
  finished_at timestamptz,
  ok boolean,
  stats jsonb not null default '{}',
  error text
);

create table if not exists biti_usage (
  resident_id uuid not null references residents on delete cascade,
  day date not null default current_date,
  messages int not null default 0,
  primary key (resident_id, day)
);

insert into settings (key, value) values
  ('biti', '{"enabled": true, "daily_messages": 30, "model": "claude-sonnet-5-5"}'),
  ('radar', '{"enabled": true, "cities": ["ירושלים"], "max_items": 8}')
on conflict (key) do nothing;

alter table civic_items enable row level security;
alter table civic_votes enable row level security;
alter table comments enable row level security;
alter table comment_reports enable row level security;
alter table sync_runs enable row level security;
alter table biti_usage enable row level security;
do $$ begin
  if exists (select 1 from pg_roles where rolname = 'anon') then
    revoke all on table civic_items, civic_votes, comments, comment_reports, sync_runs, biti_usage from anon, authenticated;
    revoke all on all sequences in schema public from anon, authenticated;
  end if;
end $$;
