-- topic photos made with an image tool and stored here (full, square thumbnail, 1200x630 share card)
create table if not exists topic_images (
  item_id bigint primary key references civic_items(id) on delete cascade,
  version bigint not null,
  photo bytea not null,
  thumb bytea not null,
  share bytea not null,
  prompt text,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now()
);
alter table topic_images enable row level security;
