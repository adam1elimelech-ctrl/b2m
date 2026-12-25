-- AI budget: $25 a month in all (Anthropic's own cap), of it at most $10 for the nightly topic searches;
-- the rest is for ביטי and residents.
update settings set value = value || '{"monthly_usd": 25, "background_usd": 10}'::jsonb where key = 'ai_budget';
insert into settings (key, value) values ('ai_budget', '{"monthly_usd": 25, "background_usd": 10, "in_per_m": 2, "out_per_m": 10, "search_each": 0.01}')
  on conflict (key) do nothing;
-- Radar topics no longer wait as drafts: publish the ones that came in with a source.
update civic_items set published = true where source = 'radar' and not published and source_url like 'https://%';
