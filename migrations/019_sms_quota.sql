-- SMS protection: which provider sent each code (only real SMS count toward the monthly quota),
-- and the quota itself: at most 50 real SMS a month, with a warning at 45.
alter table otp_requests add column if not exists provider text not null default 'simulated';
create index if not exists otp_requests_created on otp_requests (created_at);
insert into settings (key, value) values ('sms', '{"monthly_cap": 50, "warn_at": 45}') on conflict (key) do nothing;
