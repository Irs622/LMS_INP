#!/usr/bin/env bash
set -uo pipefail
# Backwards-compatible wrapper: backup OnFailure alerts go through the
# generic alert.sh with the backup event/unit.
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
exec "${SCRIPT_DIR}/alert.sh" --event backup_failed --unit inpartner-lms-backup.service "$@"
