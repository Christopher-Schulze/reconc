// Package schema owns the canonical locations of Reconc's public JSON
// contracts and the enterprise base-URL override.
package schema

// PreviousSchemaTag identifies the last published source release whose
// unchanged schema contracts remain canonical compatibility inputs and
// outputs.
const PreviousSchemaTag = "reconc-v0.9.6"

const DefaultBaseURL = "https://raw.githubusercontent.com/Christopher-Schulze/reconc/" + PreviousSchemaTag + "/schemas/v1"

const Version2BaseURL = "https://raw.githubusercontent.com/Christopher-Schulze/reconc/" + PreviousSchemaTag + "/schemas/v2"

const Version3BaseURL = "https://raw.githubusercontent.com/Christopher-Schulze/reconc/" + PreviousSchemaTag + "/schemas/v3"

const Version4BaseURL = "https://raw.githubusercontent.com/Christopher-Schulze/reconc/" + PreviousSchemaTag + "/schemas/v4"

const Version5BaseURL = "https://raw.githubusercontent.com/Christopher-Schulze/reconc/" + PreviousSchemaTag + "/schemas/v5"

// Artifact identifies one stable JSON contract emitted by Reconc.
type Artifact string

const (
	ActionLedger                Artifact = "action-ledger"
	ActionControlMap            Artifact = "action-control-map"
	ActionControlMapSignature   Artifact = "action-control-map-signature"
	ActionControlMapAuthorities Artifact = "action-control-map-authorities"
	ActionEvidence              Artifact = "action-evidence"
	CIEvidence                  Artifact = "ci-evidence"
	CIRequirement               Artifact = "ci-requirement"
	CIStatement                 Artifact = "ci-statement"
	CIVerification              Artifact = "ci-verification"
	ChallengeReceipt            Artifact = "challenge-receipt"
	PolicyLock                  Artifact = "policy-lock"
	PolicyConfig                Artifact = "policy-config"
	PolicyReport                Artifact = "policy-report"
	PolicyFixPlan               Artifact = "policy-fix-plan"
	CompletionReport            Artifact = "completion-report"
	ProofBundle                 Artifact = "proof-bundle"
	InstallationReceipt         Artifact = "installation-receipt"
	GlobalDiagnostic            Artifact = "global-diagnostic"
	GlobalLifecycle             Artifact = "global-lifecycle"
	HarnessPackManifest         Artifact = "harness-pack-manifest"
	RepositoryInstall           Artifact = "repository-install"
	RepositorySyncPlan          Artifact = "repository-sync-plan"
	RepositorySyncReport        Artifact = "repository-sync-report"
	ReleaseManifest             Artifact = "release-manifest"
	CustomRuntimeManifest       Artifact = "custom-runtime-manifest"
	CustomRuntimeLiveness       Artifact = "custom-runtime-liveness"
	CustomRuntimeConformance    Artifact = "custom-runtime-conformance"
	NeutralHookRequest          Artifact = "neutral-hook-request"
	NeutralHookResponse         Artifact = "neutral-hook-response"

	ActionLedgerURL                = Version2BaseURL + "/action-ledger.schema.json"
	ActionControlMapURL            = DefaultBaseURL + "/action-control-map.schema.json"
	ActionControlMapSignatureURL   = DefaultBaseURL + "/action-control-map-signature.schema.json"
	ActionControlMapAuthoritiesURL = DefaultBaseURL + "/action-control-map-authorities.schema.json"
	ActionEvidenceURL              = DefaultBaseURL + "/action-evidence.schema.json"
	CIEvidenceURL                  = "urn:reconc:schema:ci-evidence:v1:sha256:fbad8b6936a64d2839151cbe44d6fbadacaf3dadf51bac9d686f09ec911a85b3"
	CIRequirementURL               = "urn:reconc:schema:ci-requirement:v1:sha256:9331a35a551a2bc4ab76758c173f57e6fffbb67368d5edb1c7e106c0ae2edfa8"
	CIStatementURL                 = "urn:reconc:schema:ci-statement:v1:sha256:0bafe23b80bb194315766f0a9612f780a6b31e24c1b9b0a0d58e18e568ded7d9"
	CIVerificationURL              = "urn:reconc:schema:ci-verification:v1:sha256:82a55a94302df2678d2b145ca9cb0b370e92a04ba0591d3f2186658213b3c57e"
	LegacyPolicyLockURL            = DefaultBaseURL + "/policy-lock.schema.json"
	PreviousPolicyLockV7URL        = "urn:reconc:schema:policy-lock:v7:sha256:95a6c433806cb547c0227cfcbbe90ab76cc89f20fba7fc000cefd6c492b8724e"
	PolicyLockURL                  = "urn:reconc:schema:policy-lock:v7:sha256:19f5ec3683886f6eda61ac18461da71edff07a9fcc86a6f0b632c00745b7aead"
	PreviousPolicyLockV6URL        = "https://raw.githubusercontent.com/Christopher-Schulze/reconc/" + PreviousSchemaTag + "/schemas/v6/policy-lock.schema.json"
	PolicyLockV6URLV097            = "https://raw.githubusercontent.com/Christopher-Schulze/reconc/reconc-v0.9.7/schemas/v6/policy-lock.schema.json"
	PreviousPolicyConfigV5URL      = "urn:reconc:schema:policy-config:v5:sha256:357908e187404420ce25744dea1485b3cf8dff1401ecac7ffc3a2fe11871bb6c"
	PolicyConfigURL                = "urn:reconc:schema:policy-config:v5:sha256:46f8757024fa8e538129d987f94eb03a24b7940dafea8f6539abf8c336ea140a"
	PreviousPolicyConfigV4URL      = Version4BaseURL + "/policy-config.schema.json"
	PreviousChallengeReceiptV1URL  = "urn:reconc:schema:challenge-receipt:v1:sha256:c3d45449acaeaa184201ddad21d91d11c4bdd3622d74d54dcb6eb38904f59a07"
	BehaviorChallengeReceiptV1URL  = "urn:reconc:schema:challenge-receipt:v1:sha256:7a61fa417c387815b4b6059fb15d0c860273130c4f2144a7e1667f8ff73f9648"
	TestNamesChallengeReceiptURL   = "urn:reconc:schema:challenge-receipt:v1:sha256:04b3578b2ab1ba497f22b00d1859941d24de3c82bf968237d9f989ed6dd8ffb4"
	QuestionChallengeReceiptURL    = "urn:reconc:schema:challenge-receipt:v1:sha256:df3a1c4c9b6ecd7080ab535025658ae67f5bd844700834c4bede271954b22702"
	ChallengeReceiptURL            = "urn:reconc:schema:challenge-receipt:v1:sha256:58ee09136ee3cd73a27f1f11131e65147a20ee7345253e42483dbec7ee3959d6"
	PolicyReportURL                = DefaultBaseURL + "/policy-report.schema.json"
	PolicyFixPlanV1URL             = DefaultBaseURL + "/policy-fix-plan.schema.json"
	PolicyFixPlanURL               = "urn:reconc:schema:policy-fix-plan:v2:sha256:851c5fee27f7392b2129084d59788e0c844233d3b7f73bb7023945672b47c14f"
	PreviousCompletionReportV1URL  = DefaultBaseURL + "/completion-report.schema.json"
	CompletionReportURL            = "urn:reconc:schema:completion-report:v1:sha256:3bd35ea29e514d2ebc0cc2998a34eb6f4d3d1ed68c8239497ec77ef1d4f28051"
	PreviousProofBundleV1URL       = DefaultBaseURL + "/proof-bundle.schema.json"
	ProofBundleURL                 = "urn:reconc:schema:proof-bundle:v1:sha256:0025d87bc09049173eb0aa59e52edfdadbdb8a087aed511223039a20a6be7d4f"
	InstallationReceiptURL         = "urn:reconc:schema:installation-receipt:v2:sha256:2a5259b3820e737b64ddbf77cbe57be2b904d1924a114fcb67ba0726a94c002d"
	GlobalDiagnosticURL            = DefaultBaseURL + "/global-diagnostic.schema.json"
	GlobalLifecycleURL             = "urn:reconc:schema:global-lifecycle:v2:sha256:4b0b882eaa20dd814bb1f7ef22e27425471f5b907bbedb26668a86b4f902b261"
	HarnessPackManifestURL         = DefaultBaseURL + "/harness-pack-manifest.schema.json"
	RepositoryInstallURL           = DefaultBaseURL + "/repository-install.schema.json"
	RepositorySyncPlanURL          = Version2BaseURL + "/repository-sync-plan.schema.json"
	RepositorySyncReportURL        = Version2BaseURL + "/repository-sync-report.schema.json"
	ReleaseManifestURL             = DefaultBaseURL + "/release-manifest.schema.json"
	CustomRuntimeManifestURL       = Version2BaseURL + "/custom-runtime-manifest.schema.json"
	CustomRuntimeLivenessURL       = DefaultBaseURL + "/custom-runtime-liveness.schema.json"
	CustomRuntimeConformanceURL    = DefaultBaseURL + "/custom-runtime-conformance.schema.json"
	NeutralHookRequestURL          = DefaultBaseURL + "/neutral-hook-request.schema.json"
	NeutralHookResponseURL         = DefaultBaseURL + "/neutral-hook-response.schema.json"

	LegacyPolicyLockURLUnpinned   = "https://raw.githubusercontent.com/Christopher-Schulze/reconc/main/schemas/v1/policy-lock.schema.json"
	LegacyPolicyLockV2URL         = Version2BaseURL + "/policy-lock.schema.json"
	LegacyPolicyLockV2URLUnpinned = "https://raw.githubusercontent.com/Christopher-Schulze/reconc/main/schemas/v2/policy-lock.schema.json"
	LegacyPolicyLockV3URL         = Version3BaseURL + "/policy-lock.schema.json"
	LegacyPolicyLockV3URLUnpinned = "https://raw.githubusercontent.com/Christopher-Schulze/reconc/main/schemas/v3/policy-lock.schema.json"
	LegacyPolicyLockV4URL         = "https://raw.githubusercontent.com/Christopher-Schulze/reconc/reconc-v0.9.4/schemas/v4/policy-lock.schema.json"
	LegacyPolicyLockV6URL         = "urn:reconc:schema:policy-lock:v6:sha256:c2634f6083726b5563de867e4d4ffee325f9336f5dd99bbb6f705223e014cec7"
	LegacyPolicyConfigV4URL       = "urn:reconc:schema:policy-config:v4:sha256:7ee24299b5a1b9d270aa2b5bd75603c25a91711b01a88224a14c664df817d0db"
	LegacyPolicyLockV5URL         = Version5BaseURL + "/policy-lock.schema.json"

	LegacyPolicyLockURLV091   = "https://raw.githubusercontent.com/Christopher-Schulze/reconc/reconc-v0.9.1/schemas/v1/policy-lock.schema.json"
	LegacyPolicyLockV2URLV091 = "https://raw.githubusercontent.com/Christopher-Schulze/reconc/reconc-v0.9.1/schemas/v2/policy-lock.schema.json"
	LegacyPolicyLockV3URLV091 = "https://raw.githubusercontent.com/Christopher-Schulze/reconc/reconc-v0.9.1/schemas/v3/policy-lock.schema.json"
)

// Resolve returns the schema URL to stamp on a newly emitted artifact.
// Enterprise mirrors use the exact per-contract path owned by the registry.
func Resolve(artifact Artifact) string {
	contract, ok := CurrentContract(artifact)
	if !ok {
		return ""
	}
	return resolveContract(contract)
}
