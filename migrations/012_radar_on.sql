-- The radar and the news radar have no switch in the admin, so make sure both are on.
update settings set value = value || '{"enabled": true}'::jsonb where key in ('radar', 'news');
insert into settings (key, value) values ('radar', '{"enabled": true, "cities": [], "max_items": 8}') on conflict (key) do nothing;
insert into settings (key, value) values ('news', '{"enabled": true, "max_items": 10, "themes_per_night": 2}') on conflict (key) do nothing;
