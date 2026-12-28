package objectstore

import "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"

// Consumer is the objectstore's vault consumer identity.
const Consumer = "objectstore"

// CredentialsRequirementName names the storage credential requirement: one
// secret carrying the provider access key and secret in a fixed two-line
// form, consumed only inside Use. The value itself never appears in
// configuration — the WAXPREP_STORAGE_CREDENTIALS key names this
// requirement, nothing more.
const CredentialsRequirementName = "object-storage-credentials"

// KERequirementName names the objectstore key-encryption-key requirement:
// the 32-byte root of the per-tenant envelope encryption (decision D7),
// consumed only inside Use, wiped when the vault closes.
const KERequirementName = "objectstore-kek"

// CredentialsRequirement returns the storage credential requirement the
// composition root completes with a file location before the vault resolves.
func CredentialsRequirement() secrets.Requirement {
	return secrets.Requirement{Name: CredentialsRequirementName, Consumer: Consumer}
}

// KERequirement returns the objectstore KEK requirement the composition root
// completes with a file location before the vault resolves.
func KERequirement() secrets.Requirement {
	return secrets.Requirement{Name: KERequirementName, Consumer: Consumer}
}
