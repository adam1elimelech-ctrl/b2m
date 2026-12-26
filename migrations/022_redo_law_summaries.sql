-- law descriptions from the cheap model mixed up legal terms; written again by the stronger model
update civic_items set summary = null
where source = 'knesset' and summary is not null and updated_at >= '2026-12-26 07:50:00+00';
