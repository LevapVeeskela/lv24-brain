-- 0012_superadmin_role.sql - global role superadmin and token scope superadmin.
-- Forward-only migration: there is intentionally no down migration. Every
-- statement is idempotent so a partially applied run can be repeated.
--
-- Compatibility: no existing row changes. Users, API tokens and scopes keep
-- their values; the checks only gain the new value. The first superadmin is
-- not created here: on start the server promotes the oldest admin once when
-- no superadmin exists, writing an audit row (user.superadmin_promoted), and
-- a fresh bootstrap account is created as superadmin.

ALTER TABLE roles DROP CONSTRAINT IF EXISTS roles_name_check;
ALTER TABLE roles ADD CONSTRAINT roles_name_check
    CHECK (name IN ('superadmin', 'admin', 'member', 'viewer'));

INSERT INTO roles (name, description) VALUES
    ('superadmin', 'manage admins and superadmins, server settings, dataset jobs, user data deletion')
ON CONFLICT (name) DO NOTHING;

ALTER TABLE users DROP CONSTRAINT IF EXISTS users_role_check;
ALTER TABLE users ADD CONSTRAINT users_role_check
    CHECK (role IN ('superadmin', 'admin', 'member', 'viewer'));

ALTER TABLE api_tokens DROP CONSTRAINT IF EXISTS api_tokens_role_check;
ALTER TABLE api_tokens ADD CONSTRAINT api_tokens_role_check
    CHECK (role IN ('superadmin', 'admin', 'member', 'viewer'));

ALTER TABLE api_tokens DROP CONSTRAINT IF EXISTS api_tokens_scopes_check;
ALTER TABLE api_tokens ADD CONSTRAINT api_tokens_scopes_check
    CHECK (scopes <@ ARRAY['read', 'write', 'admin', 'superadmin']::text[]);
