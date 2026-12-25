-- a photo and a short video on a topic. Files are served by the site itself, from /assets/topics/.
alter table civic_items add column if not exists image_url text;
alter table civic_items add column if not exists video_url text;
-- the exact question people vote on, when the title alone is not a yes/no question
alter table civic_items add column if not exists vote_question text;
