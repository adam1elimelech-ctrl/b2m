-- the first automatic law descriptions (26.12 morning) spoke about "the name" and the stage; written again with the better instructions
update civic_items set summary = null
where source = 'knesset' and summary is not null and updated_at >= '2026-12-26 07:50:00+00';
