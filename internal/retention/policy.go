// Package retention owns bounded cleanup for every Reconc runtime storage
// class. It never scans or deletes files outside explicitly owned paths.
package retention

import (
	"time"

	"reconc.dev/reconc/internal/audit"
	"reconc.dev/reconc/internal/commandreceipt"
)

const (
	StateRootEnv  = "RECONC_CLAUDE_STATE_DIR"
	ReconcHomeEnv = "RECONC_HOME"
)

// ClassPolicy bounds one set of regular files.
type ClassPolicy struct {
	MaxFiles int
	MaxBytes int64
	MaxAge   time.Duration
}

// Policy is the complete product retention contract.
type Policy struct {
	ProjectRoots         ClassPolicy
	Sessions             ClassPolicy
	Reports              ClassPolicy
	Locks                ClassPolicy
	CommandProofs        ClassPolicy
	WorktreeProofs       ClassPolicy
	ChallengeReceipts    ClassPolicy
	SessionBaselines     ClassPolicy
	SessionGaps          ClassPolicy
	PolicyDecisions      ClassPolicy
	PreDecisions         ClassPolicy
	TaintResolutions     ClassPolicy
	EvidenceSegments     ClassPolicy
	GeneratedBinaries    ClassPolicy
	StateTotalBytes      int64
	RepoRuntimeBytes     int64
	AuditFileBytes       int64
	AuditArchives        int
	RunDecisionFileBytes int64
	RunDecisionArchives  int
	AbandonedTempAge     time.Duration
	OwnedTempTotalBytes  int64
	Interval             time.Duration
}

// DefaultPolicy keeps useful recent evidence while placing deterministic
// ceilings on write amplification and persistent disk use.
func DefaultPolicy() Policy {
	stateArtifactPolicy := ClassPolicy{MaxFiles: 32, MaxBytes: 512 * 1024, MaxAge: 14 * 24 * time.Hour}
	return Policy{
		ProjectRoots:         ClassPolicy{MaxFiles: 256, MaxBytes: 128 * 1024 * 1024, MaxAge: 30 * 24 * time.Hour},
		Sessions:             ClassPolicy{MaxFiles: 32, MaxBytes: 8 * 1024 * 1024, MaxAge: 14 * 24 * time.Hour},
		Reports:              ClassPolicy{MaxFiles: 32, MaxBytes: 8 * 1024 * 1024, MaxAge: 14 * 24 * time.Hour},
		Locks:                ClassPolicy{MaxFiles: 128, MaxBytes: 1024 * 1024, MaxAge: 24 * time.Hour},
		CommandProofs:        ClassPolicy{MaxFiles: 64, MaxBytes: 256 * 1024, MaxAge: 24 * time.Hour},
		WorktreeProofs:       ClassPolicy{MaxFiles: 64, MaxBytes: 4 * 1024 * 1024, MaxAge: 24 * time.Hour},
		ChallengeReceipts:    ClassPolicy{MaxFiles: 64, MaxBytes: 4 * 1024 * 1024, MaxAge: 24 * time.Hour},
		SessionBaselines:     ClassPolicy{MaxFiles: 32, MaxBytes: 8 * 1024 * 1024, MaxAge: 14 * 24 * time.Hour},
		SessionGaps:          ClassPolicy{MaxFiles: 256, MaxBytes: 1024 * 1024, MaxAge: 14 * 24 * time.Hour},
		PolicyDecisions:      ClassPolicy{MaxFiles: 1, MaxBytes: 8 * 1024 * 1024},
		PreDecisions:         stateArtifactPolicy,
		TaintResolutions:     stateArtifactPolicy,
		EvidenceSegments:     ClassPolicy{MaxFiles: 32, MaxBytes: 64 * 1024 * 1024, MaxAge: 14 * 24 * time.Hour},
		GeneratedBinaries:    ClassPolicy{MaxFiles: 8, MaxBytes: 32 * 1024 * 1024, MaxAge: 14 * 24 * time.Hour},
		StateTotalBytes:      16 * 1024 * 1024,
		RepoRuntimeBytes:     48 * 1024 * 1024,
		AuditFileBytes:       audit.DefaultMaxSizeBytes,
		AuditArchives:        audit.MaxArchiveFiles,
		RunDecisionFileBytes: 2 * 1024 * 1024,
		RunDecisionArchives:  2,
		AbandonedTempAge:     2 * time.Hour,
		OwnedTempTotalBytes:  512 * 1024 * 1024,
		Interval:             6 * time.Hour,
	}
}

// InspectionStatus distinguishes measured zeroes from unavailable projections.
type InspectionStatus string

const (
	InspectionComplete InspectionStatus = "complete"
	InspectionUnknown  InspectionStatus = "unknown"
)

// ClassReport is the deterministic cleanup result for one storage class.
type ClassReport struct {
	Name             string           `json:"name"`
	InspectionStatus InspectionStatus `json:"inspection_status,omitempty"`
	FilesKept        int              `json:"files_kept"`
	FilesDeleted     int              `json:"files_deleted"`
	BytesBefore      int64            `json:"bytes_before"`
	BytesAfter       int64            `json:"bytes_after"`
	BytesFreed       int64            `json:"bytes_freed"`
}

// Report describes one complete retention pass.
type Report struct {
	Ran                bool          `json:"ran"`
	DryRun             bool          `json:"dry_run"`
	Classes            []ClassReport `json:"classes"`
	ProjectStateBytes  int64         `json:"project_state_bytes_after"`
	ProjectStateBudget int64         `json:"project_state_byte_budget"`
	StateBytesAfter    int64         `json:"state_bytes_after"`
	StateByteBudget    int64         `json:"state_byte_budget"`
	RepoBytesAfter     int64         `json:"repo_runtime_bytes_after"`
	RepoByteBudget     int64         `json:"repo_runtime_byte_budget"`
	OwnedTempBytes     int64         `json:"owned_temp_bytes_after"`
	OwnedTempBudget    int64         `json:"owned_temp_byte_budget"`
	Errors             []string      `json:"errors,omitempty"`
	// Expected protected-state pressure completes a scan; operational errors do
	// not. Keeping the count private preserves the public diagnostic contract.
	budgetErrors int
	// unfinished tells that a routine pass left work for the next one.
	unfinished          bool
	protectedStateBytes int64
}

// Options configures one pass. Now and TempRoot exist for deterministic tests;
// zero values use the live clock and OS temp directory.
type Options struct {
	RepoRoot      string
	StateRoot     string
	ActiveSession string
	Policy        Policy
	Now           time.Time
	TempRoot      string
	DryRun        bool
	// VerifiedCommandProof carries the candidate just confirmed by its publisher.
	// It only preserves receipts; other candidates still require live inspection.
	VerifiedCommandProof *commandreceipt.Proof
}
