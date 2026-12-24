-- B2M · סכמת מסד הנתונים (PostgreSQL 15+)
-- ההרשאות נאכפות בשרת ה-Go. עקרונות: מינימום מידע, טלפון מוצפן, הפרדה בין זהות להצבעות,
-- נתונים יוצאים רק כמצרפיים, ותושב יכול למחוק את עצמו.

create extension if not exists pgcrypto;

create table settings (
  key text primary key,
  value jsonb not null,
  updated_at timestamptz not null default now()
);

insert into settings (key, value) values
  ('modules', '{"crowdfunding":true,"aid":true,"surveys":true,"campaign":true,"data_reports":true,"business":true,"verify":true}'),
  ('election_mode', 'false'),
  ('k_threshold', '50'),
  ('ai', '{"mode":"template","monthly_budget_ils":300,"used_ils":0,"cost_per_letter_ils":0.05,"switch_at":0.8,"month":""}'),
  ('quotas', '{"free_letters":3,"pro_letters":100}'),
  ('consent_version', '"pilot-2026-12"'),
  ('prices', '{"pro":49,"business":99,"campaign":990,"crowdfund_fee":0.05,"survey_min":6000,"survey_per_response":25,"survey_credit_share":0.3,"verify_check":1.5,"verify_min_month":1500,"wl_setup":15000,"wl_month":6000,"data_month":6000,"b2g":{"village":2500,"mid_city":8000,"big_city":20000}}');

-- ---------- זהות התושב ----------
create table residents (
  id uuid primary key default gen_random_uuid(),
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  name text,
  household text,
  phone_enc bytea,                 -- AES-GCM, המפתח רק בשרת
  phone_hash bytea unique,         -- HMAC לחיפוש בלי לשמור טלפון גלוי
  phone_last4 text,
  phone_verified_at timestamptz,
  phone_method text,               -- twilio | simulated
  hood text,
  street text,
  loc_method text,                 -- gps | manual
  loc_checks jsonb not null default '{}',
  doc_status text not null default 'none',   -- none | claimed | approved | rejected
  level int not null default 0 check (level between 0 and 3),
  interests text[] not null default '{}',
  onboarded boolean not null default false,
  consent_version text,
  consent_at timestamptz,
  marketing_consent boolean not null default false,
  credits numeric not null default 0,
  is_test boolean not null default true,
  deleted_at timestamptz
);

create table sessions (
  token_hash bytea primary key,
  resident_id uuid not null references residents on delete cascade,
  created_at timestamptz not null default now(),
  expires_at timestamptz not null
);

create table otp_requests (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  phone_hash bytea not null,
  ip text,
  ok boolean
);
create index on otp_requests (phone_hash, created_at);
create index on otp_requests (ip, created_at);

-- ---------- מנהלים ----------
create table admin_users (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  email text not null unique,
  pass_hash text not null
);

create table admin_sessions (
  token_hash bytea primary key,
  admin_id bigint not null references admin_users on delete cascade,
  created_at timestamptz not null default now(),
  expires_at timestamptz not null
);

-- ---------- נושאים והצבעות ----------
create table issues (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  title text not null check (char_length(title) between 3 and 140),
  description text,
  category text,
  scope text default 'שכונה',
  hood text,
  author_id uuid references residents on delete set null,
  stage int not null default 0 check (stage between 0 and 4),
  fund_goal numeric,
  official_response text,
  official_at timestamptz,
  political boolean not null default false,
  is_sample boolean not null default false
);

create table votes (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  issue_id bigint not null references issues on delete cascade,
  resident_id uuid not null references residents on delete cascade,
  value text not null check (value in ('yes','no')),
  counted boolean not null default false,
  unique (issue_id, resident_id)
);

create table letters (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  issue_id bigint references issues on delete cascade,
  resident_id uuid not null references residents on delete cascade,
  body text not null,
  mode text not null default 'template',
  status text not null default 'draft'
);

create table donations (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  issue_id bigint not null references issues on delete cascade,
  resident_id uuid not null references residents on delete cascade,
  amount numeric not null check (amount > 0 and amount <= 10000),
  fee numeric generated always as (round(amount * 0.05, 2)) stored,
  status text not null default 'pledge-pilot'
);

create table aid_posts (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  resident_id uuid not null references residents on delete cascade,
  author_name text,
  kind text not null check (kind in ('offer','need')),
  skill text,
  body text not null check (char_length(body) between 3 and 400),
  hood text,
  hidden boolean not null default false
);

create table aid_replies (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  post_id bigint not null references aid_posts on delete cascade,
  resident_id uuid not null references residents on delete cascade,
  message text not null
);

create table commitments (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  issue_id bigint references issues on delete cascade,
  org_name text not null,
  org_type text,
  body text,
  status text not null default 'wip' check (status in ('wip','ok','bad')),
  is_campaign boolean not null default false,
  is_sample boolean not null default false
);

create table businesses (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  name text not null,
  category text,
  hood text,
  offer text,
  status text not null default 'pending' check (status in ('pending','approved','paused'))
);

-- ---------- לידים, מנויים והכנסות ----------
create table leads (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  product text not null,
  org_name text,
  contact_name text,
  email text,
  phone text,
  details jsonb not null default '{}',
  price_quote numeric,
  status text not null default 'new' check (status in ('new','contacted','pilot','won','lost'))
);

create table subscriptions (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  resident_id uuid references residents on delete cascade,
  lead_id bigint references leads on delete set null,
  org_name text,
  product text not null,
  price numeric not null default 0,
  status text not null default 'trial' check (status in ('trial','active','canceled')),
  ends_at timestamptz
);

-- ---------- סקרים מאומתים ----------
create table surveys (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  client text not null,
  question text not null,
  options text[] not null,
  hood text,
  price_per_response numeric not null default 25,
  credit_share numeric not null default 0.3,
  political boolean not null default false,
  active boolean not null default true
);

create table survey_answers (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  survey_id bigint not null references surveys on delete cascade,
  resident_id uuid not null references residents on delete cascade,
  answer text not null,
  hood text,
  unique (survey_id, resident_id)
);

-- ---------- B2M Verify ----------
create table verify_clients (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  name text not null,
  plan text not null check (plan in ('api','white-label')),
  key_hash bytea not null unique,
  key_prefix text not null,
  price_per_check numeric not null default 1.5,
  monthly_fee numeric not null default 0,
  setup_fee numeric not null default 0,
  brand_color text,
  active boolean not null default true
);

create table verify_requests (
  id uuid primary key default gen_random_uuid(),
  created_at timestamptz not null default now(),
  client_id bigint not null references verify_clients on delete cascade,
  status text not null default 'pending' check (status in ('pending','approved','denied','expired')),
  resident_id uuid references residents on delete set null,
  verified boolean,
  area text,
  level int,
  charged numeric not null default 0,
  completed_at timestamptz
);

-- ---------- משפך ויומן פרטיות ----------
create table events (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  session_id text not null,
  resident_id uuid,
  step text not null,
  meta jsonb not null default '{}'
);
create index on events (step);

create table privacy_log (
  id bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  resident_id uuid,
  actor text not null default 'resident',   -- resident | admin | system
  action text not null,
  meta jsonb not null default '{}'
);

-- ---------- נתוני דוגמה (מסומנים is_sample, אפשר למחוק ממסך הניהול) ----------
insert into issues (title, description, category, scope, hood, stage, fund_goal, is_sample) values
  ('גן שעשועים מוצל ליד המרכז המסחרי','הגן חשוף לשמש ורוב היום ריק בקיץ. מבקשים הצללה, ברזיית מים וספסלים להורים.','גנים ופארקים','שכונה','גילה',1,40000,true),
  ('קו אוטובוס ישיר למרכז העיר בשעות הבוקר','בין 6:30 ל-8:30 יש צפיפות קשה וזמן נסיעה ארוך. מבקשים קו מהיר בשעות השיא.','תחבורה','שכונה','גילה',2,null,true),
  ('מעבר חציה מואר ליד בית הספר','ילדים חוצים בחושך בחורף. מבקשים תאורה ופס האטה.','בטיחות','רחוב','גילה',3,null,true),
  ('שוק איכרים בימי שישי בכיכר','שוק קטן של חקלאים ויוצרים מהאזור, בבוקר עד הצהריים.','עסקים מקומיים','שכונה','גילה',0,12000,true),
  ('פינוי פסולת גושית פעמיים בשבוע','ערימות גזם ורהיטים נשארות ברחוב ימים שלמים.','ניקיון','שכונה','גילה',0,null,true);

insert into commitments (issue_id, org_name, org_type, body, status, is_sample)
  select id, 'חבר מועצה (דוגמה)', 'נבחר ציבור', 'התחייב להעלות את הנושא לסדר היום', 'wip', true
    from issues where title like 'גן שעשועים%';
