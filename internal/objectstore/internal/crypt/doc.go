// Package crypt holds the objectstore's envelope encryption: per-tenant
// data keys derived from the vault-held key-encryption key by HMAC-SHA256
// domain separation, AES-256-GCM sealing, and the chunked stream format
// that seals blobs of arbitrary size without buffering them.
//
// The construction follows the Stage 07 identity precedent (AES-256-GCM
// over standard-library primitives, key versions recorded per row, rotation
// adds versions and never edits one) with two deliberate extensions: the
// data-key derivation binds the tenant's raw 16-byte identifier — fixed
// width, no string canonicalization, so one tenant has exactly one data key
// — and the presign-token key derivation includes the key version, so a
// rotation mass-revokes outstanding tokens, which is the revocation
// mechanism.
//
// Key material arrives only through the vault's Use callback and leaves
// this package at most once, to the token authority, never beyond.
package crypt
