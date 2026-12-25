-- In-app notifications, web push subscriptions and each resident's notification choices.
create table if not exists notifications (
  id bigint generated always as identity primary key,
  resident_id uuid not null references residents on delete cascade,
  kind text not null,                 -- votes | discussion | updates | city | digest
  title text not null,
  body text not null default '',
  url text not null default '',
  created_at timestamptz not null default now(),
  read_at timestamptz
);
create index if not exists notifications_res on notifications (resident_id, created_at desc);

create table if not exists push_subs (
  id bigint generated always as identity primary key,
  resident_id uuid not null references residents on delete cascade,
  endpoint text not null unique,
  p256dh text not null,
  auth text not null,
  created_at timestamptz not null default now(),
  last_ok timestamptz
);
create index if not exists push_subs_res on push_subs (resident_id);

alter table residents add column if not exists notify jsonb not null default
  '{"push":true,"email":false,"whatsapp":false,"quiet":true,"shabbat":false,"kinds":{"votes":true,"discussion":true,"updates":true,"city":true,"digest":true}}';
alter table residents add column if not exists email_enc bytea;
alter table residents add column if not exists email_hint text;

alter table notifications enable row level security;
alter table push_subs enable row level security;
do $$ begin
  if exists (select 1 from pg_roles where rolname = 'anon') then
    revoke all on table notifications, push_subs from anon, authenticated;
    revoke all on all sequences in schema public from anon, authenticated;
  end if;
end $$;
