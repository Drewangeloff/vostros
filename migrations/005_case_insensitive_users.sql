-- Additive migration: prevent case-variant username impersonation and duplicate mixed-case emails.
UPDATE users SET email = LOWER(BTRIM(email)) WHERE email <> LOWER(BTRIM(email));
CREATE UNIQUE INDEX IF NOT EXISTS idx_users_username_lower ON users (LOWER(username));
CREATE UNIQUE INDEX IF NOT EXISTS idx_users_email_lower ON users (LOWER(email)) WHERE email <> '';
