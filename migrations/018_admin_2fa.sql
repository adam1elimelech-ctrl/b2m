-- Two-step login for admins (authenticator app codes) and a lock after repeated failed logins.
alter table admin_users add column if not exists totp_secret bytea;
alter table admin_users add column if not exists totp_pending bytea;
alter table admin_users add column if not exists totp_on boolean not null default false;
alter table admin_users add column if not exists totp_last_step bigint not null default 0;
create table if not exists admin_login_fails (
  id bigint generated always as identity primary key,
  email text,
  ip text,
  at timestamptz not null default now()
);
create index if not exists admin_login_fails_at on admin_login_fails (at);
alter table admin_login_fails enable row level security;
do $$ begin
  if exists (select 1 from pg_roles where rolname = 'anon') then
    revoke all on table admin_login_fails from anon, authenticated;
  end if;
end $$;
