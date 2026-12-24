package identity

import "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"

// Identity fault codes, fixed technical identifiers. Authentication codes
// live in the authentication category and authorization codes in the
// authorization category, never one module raising both.
const (
	// Authentication surface.
	codeSignatureInvalid   = "IDENT-SIGNATURE-INVALID"
	codeSharedSecretFailed = "IDENT-SHARED-SECRET-INVALID"
	codeTokenInvalid       = "IDENT-TOKEN-INVALID"
	codeTokenExpired       = "IDENT-TOKEN-EXPIRED"
	codeTokenAudience      = "IDENT-TOKEN-AUDIENCE"
	codeResolutionSuspend  = "IDENT-RESOLUTION-SUSPENDED"
	codeContinuityMismatch = "IDENT-CONTINUITY-MISMATCH"
	codeKeyUnusable        = "IDENT-KEY-UNUSABLE"

	// Authorization surface.
	codeOwnerUnresolvable = "IDENT-OWNER-UNRESOLVED"
	codeOwnerMalformed    = "IDENT-OWNER-MALFORMED"
	codeDenied            = "IDENT-DENIED"

	// Construction and lifecycle.
	codeInvalidSettings = "IDENT-INVALID-SETTINGS"
	codeNilScope        = "IDENT-NIL-SCOPE"
	codeNilLogger       = "IDENT-NIL-LOGGER"
	codeNilPool         = "IDENT-NIL-POOL"
	codeNilStore        = "IDENT-NIL-STORE"
	codeNilNow          = "IDENT-NIL-NOW"
	codeKeyResolution   = "IDENT-KEY-RESOLUTION"
	codeStartState      = "IDENT-START-STATE"
)

// Fault details, fixed technical strings. They never echo rejected material,
// never name which byte of a signature failed, and never say whether an
// identity existed: enumeration is an attack, and the fixed-detail rule
// exists for exactly this surface.
const (
	detailSignatureInvalid   = "the signature did not verify"
	detailSharedSecretFailed = "the shared secret did not verify"
	detailTokenInvalid       = "the token did not verify"
	detailTokenExpired       = "the token expired"
	detailTokenAudience      = "the token was not issued for this audience"
	detailResolutionSuspend  = "the external identity is suspended pending re-verification"
	detailContinuityMismatch = "the channel's identity signal changed underneath the external identity; resolution is suspended until re-verification"
	detailKeyUnusable        = "the key material did not arrive in a usable form"
	detailOwnerUnresolvable  = "the owner value does not resolve to a known principal in this tenant"
	detailOwnerMalformed     = "the owner value is not a principal identifier's form"
	detailDenied             = "the access decision denied the request"
	detailInvalidSettings    = "identity settings must carry positive session and retention budgets"
	detailNilScope           = "a secrets scope is required; the identity keys are secrets"
	detailNilLogger          = "a logger is required; the identity service logs through the shared constructed logger"
	detailNilPool            = "a persistence pool is required; the identity store runs through the shared Runner"
	detailNilStore           = "an identity store is required"
	detailNilNow             = "a clock is required; time is injected, never ambient"
	detailKeyResolution      = "the identity key material could not be resolved from the vault"
	detailStartState         = "start was called on an identity service that already started or was stopped"
)

// The categories the two halves raise, named once for the tests that keep
// them separate: authentication says "I do not know who you are",
// authorization says "I know who you are, and the answer is no".
var (
	authenticationCategory = faults.CategoryAuthentication
	authorizationCategory  = faults.CategoryAuthorization
)
