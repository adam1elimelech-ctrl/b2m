-- B2ME מתחבר למסד כבעלים של הטבלאות. כאן נסגרת כל גישה אחרת:
-- ב-Supabase הטבלאות ב-public חשופות דרך ה-Data API, ולכן מפעילים RLS בלי מדיניות (חסום לכולם חוץ מהבעלים)
-- ושוללים הרשאות מתפקידי anon ו-authenticated. על PostgreSQL רגיל זה פשוט לא משנה כלום.
do $$
declare t record;
begin
  for t in select tablename from pg_tables where schemaname = 'public' loop
    execute format('alter table public.%I enable row level security', t.tablename);
  end loop;
  if exists (select 1 from pg_roles where rolname = 'anon') then
    execute 'revoke all on all tables in schema public from anon, authenticated';
    execute 'revoke all on all sequences in schema public from anon, authenticated';
    execute 'revoke all on all functions in schema public from anon, authenticated';
    execute 'alter default privileges in schema public revoke all on tables from anon, authenticated';
    execute 'alter default privileges in schema public revoke all on sequences from anon, authenticated';
  end if;
end $$;
