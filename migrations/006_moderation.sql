alter table comments add column if not exists flag_reason text;
alter table issues add column if not exists flag_reason text;
alter table aid_posts add column if not exists flag_reason text;
