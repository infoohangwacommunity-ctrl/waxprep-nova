// Package identitymodel holds the identity domain's types: the typed
// identifiers, the fixed technical vocabularies, the record shapes and the
// store contract. It implements the "Identity and security" responsibility
// line's data half for Stage 07; the behaviour half lives in the parent
// internal/identity package and its stores.
//
// It does not own: authentication flows (the future channel adapters, Stage
// 15), authorization decisions (the parent package's engine), encryption
// (internal/identity/internal/crypt), or any storage mechanics (the pgstore
// and memstore packages). It holds no descriptive fact about any student:
// the record types below have no column or field for a name, an age, a
// school, a class or any category — identity is a boundary, not a profile,
// and the compiler-visible shape of these types is the blank check made
// structural.
//
// The package is internal to the identity tree, so nothing outside
// internal/identity/** can import it. That is one half of the security
// context's construction monopoly: the only construction surface the rest of
// the repository can see is the parent package's re-exported constructors.
package identitymodel
