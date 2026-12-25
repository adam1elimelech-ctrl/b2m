-- The pilot covers every city and town in Israel, not only Jerusalem.
alter table issues add column if not exists city text not null default 'ירושלים';
create index if not exists issues_city on issues (city, hood);
update settings set value = '{"enabled": true, "cities": [], "max_items": 8}'
  where key = 'radar' and value->'cities' = '["ירושלים"]'::jsonb;
