-- Address documents for "תושב מאומת" (level 3). The file is encrypted (AES-256-GCM) before it
-- reaches the database, and is deleted as soon as an admin approves or rejects it.
create table if not exists resident_docs (
  resident_id uuid primary key references residents(id) on delete cascade,
  created_at timestamptz not null default now(),
  mime text not null,
  size_bytes int not null,
  data_enc bytea not null
);

alter table resident_docs enable row level security;
do $$ begin
  if exists (select 1 from pg_roles where rolname = 'anon') then
    revoke all on table resident_docs from anon, authenticated;
  end if;
end $$;
