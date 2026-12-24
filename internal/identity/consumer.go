package identity

import "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"

// Consumer is the fixed secrets consumer name for the identity service, so
// the composition root can resolve exactly one scope for its keys.
const Consumer = "identity"

// KERequirementName is the credential requirement whose secret material is
// the key-encryption key: the 32-byte root of the field-level encryption
// envelope.
const KERequirementName = "identity-kek"

// PepperRequirementName is the credential requirement whose secret material
// is the blind-index pepper: its own secret, separate from the KEK because
// it serves a different property — deterministic lookup — and its compromise
// must not degrade the encryption or vice versa.
const PepperRequirementName = "identity-index-pepper"

// KERequirement returns the credential requirement the identity service
// consumes for its key-encryption key. The composition root resolves it
// against the secrets source; production policy is derived from the
// validated environment, and the material is consumed only inside a Use
// callback.
func KERequirement() secrets.Requirement {
	return secrets.Requirement{Name: KERequirementName, Consumer: Consumer}
}

// PepperRequirement returns the credential requirement the identity service
// consumes for its blind-index pepper.
func PepperRequirement() secrets.Requirement {
	return secrets.Requirement{Name: PepperRequirementName, Consumer: Consumer}
}
