-- INPARTNER LMS — least-privilege database roles.
--
-- Problem: a single `inpartner` role that owns every table can TRUNCATE /
-- UPDATE / DELETE audit_logs and disable its append-only trigger, so the
-- audit hash chain only proves integrity against everyone EXCEPT the
-- application's own credentials. Split into three roles:
--
--   inpartner_migrate  owns the schema; used ONLY by deploy/migrate/restore
--   inpartner_app      DML for the running app; audit_logs is SELECT+INSERT
--   inpartner_backup   SELECT-only for pg_dump; CREATEDB for drill scratch
--
-- Usage (as superuser, AFTER migrations; re-run after every deploy that
-- adds tables so grants on new objects are applied):
--   1. Edit the three passwords below (or set them afterwards with
--      \password and delete them from this file copy).
--   2. sudo -u postgres psql -d inpartner_lms -f roles.sql
--   3. Point /etc/inpartner-lms/env DATABASE_URL at inpartner_app and
--      /etc/inpartner-lms/backup.env DATABASE_URL at inpartner_backup.
--      Keep inpartner_migrate credentials only in the operator's password
--      manager; deploy-release.sh runs migrate with the app env today, so
--      until that is split, treat the app env file as migrate-capable and
--      keep it 0640 root:inpartner.
--   4. Verify: the checks at the bottom must all return false/ok.
--
-- Existing single-role installs: objects are owned by `inpartner`. Either
-- rename that role to inpartner_migrate (ALTER ROLE inpartner RENAME TO
-- inpartner_migrate) before running this, or REASSIGN OWNED BY inpartner
-- TO inpartner_migrate afterwards. Do not leave the app running as owner.

\set ON_ERROR_STOP on

DO $$
BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'inpartner_migrate') THEN
    CREATE ROLE inpartner_migrate LOGIN PASSWORD 'CHANGE_ME_MIGRATE';
  END IF;
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'inpartner_app') THEN
    CREATE ROLE inpartner_app LOGIN PASSWORD 'CHANGE_ME_APP';
  END IF;
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'inpartner_backup') THEN
    CREATE ROLE inpartner_backup LOGIN CREATEDB PASSWORD 'CHANGE_ME_BACKUP';
  END IF;
END
$$;

-- Nobody is superuser / replication / bypassrls; only backup may create
-- the drill scratch database.
ALTER ROLE inpartner_migrate NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
ALTER ROLE inpartner_app     NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
ALTER ROLE inpartner_backup  NOSUPERUSER CREATEDB   NOCREATEROLE NOREPLICATION NOBYPASSRLS;

REVOKE ALL ON DATABASE inpartner_lms FROM PUBLIC;
GRANT CONNECT ON DATABASE inpartner_lms TO inpartner_migrate, inpartner_app, inpartner_backup;

REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO inpartner_app, inpartner_backup;
GRANT ALL ON SCHEMA public TO inpartner_migrate;

-- App: full DML except the audit trail, which is append-only for it.
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO inpartner_app;
REVOKE UPDATE, DELETE, TRUNCATE ON audit_logs FROM inpartner_app;
GRANT SELECT, INSERT ON audit_logs TO inpartner_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO inpartner_app;

-- Backup: read everything, write nothing (pg_dump needs SELECT + sequence
-- reads; the drill restores into a scratch DB it owns via CREATEDB).
GRANT SELECT ON ALL TABLES IN SCHEMA public TO inpartner_backup;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO inpartner_backup;

-- Future objects created by migrations inherit the same shape. Note the
-- audit_logs exception cannot be expressed as a default privilege, which
-- is why this file is re-run after deploys that touch audit_logs.
ALTER DEFAULT PRIVILEGES FOR ROLE inpartner_migrate IN SCHEMA public
  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO inpartner_app;
ALTER DEFAULT PRIVILEGES FOR ROLE inpartner_migrate IN SCHEMA public
  GRANT USAGE, SELECT ON SEQUENCES TO inpartner_app;
ALTER DEFAULT PRIVILEGES FOR ROLE inpartner_migrate IN SCHEMA public
  GRANT SELECT ON TABLES TO inpartner_backup;
ALTER DEFAULT PRIVILEGES FOR ROLE inpartner_migrate IN SCHEMA public
  GRANT SELECT ON SEQUENCES TO inpartner_backup;

-- Verification (expect: app_can_tamper_audit=false, backup_can_write=false,
-- app_is_owner=false).
SELECT
  has_table_privilege('inpartner_app', 'audit_logs', 'UPDATE')
    OR has_table_privilege('inpartner_app', 'audit_logs', 'DELETE')
    OR has_table_privilege('inpartner_app', 'audit_logs', 'TRUNCATE')
    AS app_can_tamper_audit,
  has_table_privilege('inpartner_backup', 'users', 'INSERT')
    OR has_table_privilege('inpartner_backup', 'users', 'UPDATE')
    OR has_table_privilege('inpartner_backup', 'users', 'DELETE')
    AS backup_can_write,
  (SELECT pg_get_userbyid(relowner) = 'inpartner_app'
     FROM pg_class WHERE relname = 'audit_logs') AS app_is_owner;
