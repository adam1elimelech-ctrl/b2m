-- extra photos and videos for a topic: a gallery on the topic page (the cover stays civic_items.image_url)
create table if not exists topic_media (
  id bigserial primary key,
  item_id bigint not null references civic_items(id) on delete cascade,
  kind text not null check (kind in ('image','video')),
  url text,                 -- a link (YouTube / Vimeo / https file) when the file is not stored here
  body bytea,               -- an uploaded photo (jpeg) or video (mp4/webm)
  thumb bytea,              -- small jpeg for the admin list and video poster
  mime text,
  caption text,
  sort int not null default 0,
  created_at timestamptz not null default now()
);
create index if not exists topic_media_item on topic_media(item_id, sort, id);
alter table topic_media enable row level security;
