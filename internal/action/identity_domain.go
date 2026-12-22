package action

// IdentityDomain separates the keyed identities of one key by purpose, so a
// value recorded for one purpose never matches the same value in another.
type IdentityDomain string

const (
	DomainServer           IdentityDomain = "reconc/action/server/v1"
	DomainRepository       IdentityDomain = "reconc/action/repository/v1"
	DomainWorkingDirectory IdentityDomain = "reconc/action/working-directory/v1"
	DomainArgv             IdentityDomain = "reconc/action/argv/v1"
	DomainEnvironmentName  IdentityDomain = "reconc/action/environment-names/v1"
	DomainEnvironment      IdentityDomain = "reconc/action/environment-value/v1"
	DomainArgument         IdentityDomain = "reconc/action/argument/v1"
	DomainResult           IdentityDomain = "reconc/action/result/v1"
	DomainUpstream         IdentityDomain = "reconc/action/upstream-request/v1"
	DomainApproval         IdentityDomain = "reconc/action/approval/v1"
	DomainBudget           IdentityDomain = "reconc/action/budget/v1"
	DomainLedger           IdentityDomain = "reconc/action/ledger/v1"
	DomainRun              IdentityDomain = "reconc/action/run/v1"
	DomainSession          IdentityDomain = "reconc/action/session/v1"
	DomainContext          IdentityDomain = "reconc/action/context/v1"
	DomainState            IdentityDomain = "reconc/action/state/v1"
	DomainTransaction      IdentityDomain = "reconc/action/state-transaction/v1"
	DomainCredential       IdentityDomain = "reconc/action/credential/v1"
	DomainInspection       IdentityDomain = "reconc/action/inspection/v1"
	DomainCallID           IdentityDomain = "reconc/action/call-id/v1"
)

func (d IdentityDomain) Valid() bool {
	switch d {
	case DomainServer, DomainRepository, DomainWorkingDirectory, DomainArgv, DomainEnvironmentName,
		DomainEnvironment, DomainArgument, DomainResult, DomainUpstream,
		DomainApproval, DomainBudget, DomainLedger, DomainRun, DomainSession,
		DomainContext, DomainState, DomainTransaction, DomainCredential, DomainInspection, DomainCallID:
		return true
	default:
		return false
	}
}
