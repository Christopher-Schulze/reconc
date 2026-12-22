// Package repositoryignore owns the single managed .gitignore block used by
// every Reconc onboarding path.
package repositoryignore

import (
	"fmt"

	"reconc.dev/reconc/internal/ingest"
)

const (
	// RelativePath is the repository-relative ignore file managed by Reconc.
	RelativePath = ".gitignore"
	// BlockStart and BlockEnd delimit the only section Reconc may replace.
	BlockStart = "# >>> reconc bootstrap runtime"
	BlockEnd   = "# <<< reconc bootstrap runtime"
)

// Body returns the stable ignore rules for Reconc-owned runtime state. The
// compiled policy lockfile remains committable.
func Body() string {
	return fmt.Sprintf(`/tools/reconc/dist/
/tools/reconc/bin/hook-target
.reconc/*
!.reconc/
!%s
!.reconc/install.lock.json
.reconc/audit.jsonl*
.reconc/cache/
.reconc/locks/
.reconc/reports/
.reconc/run/
.reconc/sessions/
.reconc/task-transaction.json
.reconc/bootstrap-*.json
*.reconc-candidate-*
*.reconc-remove-candidate-*`, ingest.LockfilePath)
}
