package database

import (
	"fmt"
	"strings"
)

// AllowProductionMigrateDownEnv is the environment variable that must carry
// ProductionMigrateDownOverride for a down migration to run in production.
// rollback.sh sets it only after its own guards pass (exact
// --confirm-schema-rollback plus a verified --backup-file); a bare
// `migrate down` in production is refused before any DB connection.
const AllowProductionMigrateDownEnv = "ALLOW_PRODUCTION_MIGRATE_DOWN"

// ProductionMigrateDownOverride is the exact token required in
// AllowProductionMigrateDownEnv. It is deliberately not a boolean: typing
// "1" or "true" must not be enough to drop schema in production.
const ProductionMigrateDownOverride = "I_UNDERSTAND_SCHEMA_ROLLBACK"

// CheckMigrateDown reports whether a down migration may run in appEnv.
// Production refuses unless override is exactly
// ProductionMigrateDownOverride. Down migrations can be destructive
// (down 00001 drops all 23 LMS tables), so this guard runs before the
// caller connects to the database. Other environments are unrestricted:
// local/test schema rollback is a normal development operation.
// CheckMigrateDownTo validates an explicit schema rollback from current to
// target. Rules, in every environment: target must be a real downgrade
// (0 <= target < current). In production additionally: the override token
// must be exact, and target 0 (down 00001 drops every table) is refused
// outright — restoring a backup is the only supported path to an empty
// schema, never a migration.
func CheckMigrateDownTo(appEnv, override string, current, target int64) error {
	if current <= 0 {
		return fmt.Errorf("refusing migrate down: current schema version %d is not migratable down", current)
	}
	if target < 0 || target >= current {
		return fmt.Errorf("refusing migrate down-to %d from schema version %d: target must satisfy 0 <= target < current (explicit downgrade only)", target, current)
	}
	if strings.EqualFold(strings.TrimSpace(appEnv), "production") && target == 0 {
		return fmt.Errorf("refusing migrate down-to 0 in production: down 00001 drops all LMS tables. Restore a verified backup instead")
	}
	return CheckMigrateDown(appEnv, override)
}

func CheckMigrateDown(appEnv, override string) error {
	if strings.EqualFold(strings.TrimSpace(appEnv), "production") &&
		override != ProductionMigrateDownOverride {
		return fmt.Errorf(
			"refusing migrate down in production: down migrations can be destructive "+
				"(down 00001 drops 23 tables). Take a verified backup first, then use "+
				"rollback.sh --migrate-down --confirm-schema-rollback <target_version> "+
				"--backup-file <path>, or set %s=%s explicitly if you really mean it",
			AllowProductionMigrateDownEnv, ProductionMigrateDownOverride)
	}
	return nil
}
