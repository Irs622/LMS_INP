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
-- Usage (as superuser; safe & idempotent before AND after migrations):
--   1. Edit the three passwords below (or set them afterwards with
--      \password and remove them from this file copy). This script refuses
--      to create a role whose password is empty or still starts with
--      CHANGE_ME.
--   2. Before the first migration (after creating database inpartner_lms):
--        sudo -u postgres psql -d inpartner_lms -f deploy/sql/roles.sql
--      Run migrations using /etc/inpartner-lms/migrate.env (0600 root:root).
--   3. After the first migration (and after deploys that add/recreate
--      audit_logs or new tables), re-run this file so table-level grants
--      and the append-only audit verification are applied:
--        sudo -u postgres psql -d inpartner_lms -f deploy/sql/roles.sql
--   4. Point:
--        /etc/inpartner-lms/migrate.env  -> inpartner_migrate (0600 root:root)
--        /etc/inpartner-lms/env          -> inpartner_app     (0640 root:inpartner-lms)
--        /etc/inpartner-lms/backup.env   -> inpartner_backup  (0640 root:inpartner-lms)
--
-- Existing single-role installs: objects are owned by `inpartner`. Either
-- rename that role to inpartner_migrate (ALTER ROLE inpartner RENAME TO
-- inpartner_migrate) before running this, or REASSIGN OWNED BY inpartner
-- TO inpartner_migrate afterwards. Do not leave the app running as owner.

\set ON_ERROR_STOP on

DO $$
DECLARE
  v_migrate_pw text := 'CHANGE_ME_MIGRATE';
  v_app_pw     text := 'CHANGE_ME_APP';
  v_backup_pw  text := 'CHANGE_ME_BACKUP';
BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'inpartner_migrate') THEN
    IF btrim(v_migrate_pw) = '' OR upper(btrim(v_migrate_pw)) LIKE 'CHANGE_ME%' THEN
      RAISE EXCEPTION 'Refusing to create inpartner_migrate with placeholder password; replace CHANGE_ME_MIGRATE before running roles.sql';
    END IF;
    EXECUTE format('CREATE ROLE inpartner_migrate LOGIN PASSWORD %L', v_migrate_pw);
  END IF;
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'inpartner_app') THEN
    IF btrim(v_app_pw) = '' OR upper(btrim(v_app_pw)) LIKE 'CHANGE_ME%' THEN
      RAISE EXCEPTION 'Refusing to create inpartner_app with placeholder password; replace CHANGE_ME_APP before running roles.sql';
    END IF;
    EXECUTE format('CREATE ROLE inpartner_app LOGIN PASSWORD %L', v_app_pw);
  END IF;
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'inpartner_backup') THEN
    IF btrim(v_backup_pw) = '' OR upper(btrim(v_backup_pw)) LIKE 'CHANGE_ME%' THEN
      RAISE EXCEPTION 'Refusing to create inpartner_backup with placeholder password; replace CHANGE_ME_BACKUP before running roles.sql';
    END IF;
    EXECUTE format('CREATE ROLE inpartner_backup LOGIN CREATEDB PASSWORD %L', v_backup_pw);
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
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO inpartner_app;

-- Backup: read everything, write nothing (pg_dump needs SELECT + sequence
-- reads; the drill restores into a scratch DB it owns via CREATEDB).
GRANT SELECT ON ALL TABLES IN SCHEMA public TO inpartner_backup;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO inpartner_backup;

-- Future objects created by migrations inherit the same shape. Note the
-- audit_logs exception cannot be expressed as a default privilege, which
-- is why this file is re-run after deploys that touch audit_logs and
-- after database restores.
ALTER DEFAULT PRIVILEGES FOR ROLE inpartner_migrate IN SCHEMA public
  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO inpartner_app;
ALTER DEFAULT PRIVILEGES FOR ROLE inpartner_migrate IN SCHEMA public
  GRANT USAGE, SELECT ON SEQUENCES TO inpartner_app;
ALTER DEFAULT PRIVILEGES FOR ROLE inpartner_migrate IN SCHEMA public
  GRANT SELECT ON TABLES TO inpartner_backup;
ALTER DEFAULT PRIVILEGES FOR ROLE inpartner_migrate IN SCHEMA public
  GRANT SELECT ON SEQUENCES TO inpartner_backup;

DO $$
DECLARE
  v_app_tamper     boolean;
  v_backup_write   boolean;
  v_app_is_owner   boolean;
BEGIN
  IF to_regclass('public.audit_logs') IS NULL THEN
    RAISE NOTICE 'public.audit_logs does not exist yet; re-run deploy/sql/roles.sql after running migrate up to lock down audit_logs.';
    RETURN;
  END IF;

  REVOKE UPDATE, DELETE, TRUNCATE ON public.audit_logs FROM inpartner_app;
  GRANT SELECT, INSERT ON public.audit_logs TO inpartner_app;

  v_app_tamper :=
    has_table_privilege('inpartner_app', 'public.audit_logs', 'UPDATE')
    OR has_table_privilege('inpartner_app', 'public.audit_logs', 'DELETE')
    OR has_table_privilege('inpartner_app', 'public.audit_logs', 'TRUNCATE');

  v_app_is_owner := COALESCE(
    (SELECT pg_get_userbyid(relowner) = 'inpartner_app'
       FROM pg_class WHERE oid = to_regclass('public.audit_logs')),
    false
  );

  IF v_app_tamper OR v_app_is_owner THEN
    RAISE EXCEPTION 'audit_logs least-privilege check failed (app_can_tamper_audit=%, app_is_owner=%)', v_app_tamper, v_app_is_owner;
  END IF;

  IF to_regclass('public.users') IS NOT NULL THEN
    v_backup_write :=
      has_table_privilege('inpartner_backup', 'public.users', 'INSERT')
      OR has_table_privilege('inpartner_backup', 'public.users', 'UPDATE')
      OR has_table_privilege('inpartner_backup', 'public.users', 'DELETE');
    IF v_backup_write THEN
      RAISE EXCEPTION 'backup least-privilege check failed (backup_can_write=true on public.users)';
    END IF;
  END IF;
END
$$;

-- Verification summary when tables exist (expect all false).
SELECT
  CASE WHEN to_regclass('public.audit_logs') IS NOT NULL THEN
    has_table_privilege('inpartner_app', 'public.audit_logs', 'UPDATE')
      OR has_table_privilege('inpartner_app', 'public.audit_logs', 'DELETE')
      OR has_table_privilege('inpartner_app', 'public.audit_logs', 'TRUNCATE')
  ELSE NULL END AS app_can_tamper_audit,
  CASE WHEN to_regclass('public.users') IS NOT NULL THEN
    has_table_privilege('inpartner_backup', 'public.users', 'INSERT')
      OR has_table_privilege('inpartner_backup', 'public.users', 'UPDATE')
      OR has_table_privilege('inpartner_backup', 'public.users', 'DELETE')
  ELSE NULL END AS backup_can_write,
  CASE WHEN to_regclass('public.audit_logs') IS NOT NULL THEN
    (SELECT pg_get_userbyid(relowner) = 'inpartner_app'
       FROM pg_class WHERE oid = to_regclass('public.audit_logs'))
  ELSE NULL END AS app_is_owner;
