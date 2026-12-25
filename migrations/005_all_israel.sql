-- The pilot covers every city and town in Israel, not only Jerusalem.
-- A resident's city now comes from their verified location (GPS or the chosen address).
alter table residents alter column city drop not null;
alter table residents alter column city drop default;
update residents set city = null where loc_method is null;
alter table issues add column if not exists city text;
update issues set city = 'ירושלים' where city is null;
create index if not exists issues_city on issues (city, hood);
update settings set value = jsonb_set(value, '{cities}', '[]'::jsonb) where key = 'radar';
