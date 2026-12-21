package secrets

// Fault codes for the acquisition layer. They are this package's stable
// operational vocabulary: callers match codes, never detail prose, and no
// code below is ever built from credential material, so a fault rendered by
// internal/faults cannot leak anything through its identity.
const (
	// Requirement validation and identity.
	codeReqInvalidName   = "REQ-INVALID-NAME"
	codeReqInvalidFile   = "REQ-INVALID-FILE"
	codeReqDuplicateName = "REQ-DUPLICATE-NAME"

	// Material acquisition.
	codeSecretUnavailable     = "SECRET-UNAVAILABLE"
	codeSecretOversized       = "SECRET-OVERSIZED"
	codeSecretEmpty           = "SECRET-EMPTY"
	codeSecretFilePermissions = "SECRET-FILE-PERMISSIONS"
	codeSecretEnvForbidden    = "SECRET-ENV-FORBIDDEN"
	codeSecretEnvNil          = "SECRET-ENV-NIL"
	codeSecretCancelled       = "SECRET-CANCELLED"
	codeSecretUnexpected      = "SECRET-UNEXPECTED"
	codeSecretResolveFailed   = "SECRET-RESOLVE-FAILED"

	// Vault lifecycle.
	codeVaultClosed = "SECRET-VAULT-CLOSED"

	// Consumer scoping.
	codeScopeUnknown     = "SCOPE-UNKNOWN"
	codeSecretNotGranted = "SECRET-NOT-GRANTED"
)
