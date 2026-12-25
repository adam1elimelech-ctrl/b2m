-- "news": topics people are talking about in the news and on social networks, framed as a neutral yes/no question.
alter table civic_items drop constraint if exists civic_items_kind_check;
alter table civic_items add constraint civic_items_kind_check check (kind in ('bill','gov','budget','city','news'));
insert into settings (key, value) values ('news', '{"enabled": true, "max_items": 6}') on conflict (key) do nothing;
