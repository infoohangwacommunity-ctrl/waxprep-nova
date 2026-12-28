// Package pgstore implements the identity domain's PostgreSQL store: the
// identitymodel.Store contract over the shared persistence pool, with every
// statement in a named constant, every operation under the row-level
// security stamp, and every error funnelled through the shared fault model
// once. It implements the storage half of the "Identity and security"
// responsibility line for Stage 07.
//
// It does not own: the key material (the identity service seals and indexes
// external identity values before they arrive here), the decision engine
// (the parent package), or the migrations of other owners. The store is the
// enforcement point at the data boundary: every operation requires a
// security context on the context.Context, refuses without one, and stamps
// the transaction it runs in, so the database's row-level security policies
// enforce underneath what the contract enforces above — two walls, one
// answer.
package pgstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// Store fault codes, fixed technical identifiers.
const (
	codeNilPool     = "IDENT-NIL-POOL"
	codeNoContext   = "IDENT-NO-CONTEXT"
	codeWrongTenant = "IDENT-WRONG-TENANT"
	codeStoreFault  = "IDENT-STORE-FAULT"
	codeDenied      = "IDENT-DENIED"
)

// Fault details, fixed technical strings.
const (
	detailNilPool     = "a persistence pool is required; the identity store runs through the shared Runner"
	detailNoContext   = "the request carries no security context; unauthenticated is denied, never defaulted"
	detailWrongTenant = "the request's tenant does not match the record's tenant; the tenant is resolved by the system, never claimed by the caller"
	detailStoreFault  = "the identity store operation failed"
	detailDenied      = "the access decision denied the request"
)

// codePGUniqueViolation is PostgreSQL's unique-constraint SQLSTATE.
const codePGUniqueViolation = "23505"

// The store's statements, one named constant each. The tenant predicates
// ride with the statements; the row-level security policies underneath ride
// with the stamp. A read in the wrong tenant is indistinguishable from a
// read of a record that never existed.
const (
	sqlSelectTenant = `
SELECT id, created_at, version FROM tenants WHERE id = $1
`
	sqlInsertPrincipal = `
INSERT INTO principals (id, kind, tenant_id, created_at, updated_at, version)
    VALUES ($1, $2, $3, $4, $5, $6)
`
	sqlSelectPrincipal = `
SELECT id, kind, tenant_id, created_at, updated_at, version
    FROM principals WHERE id = $1 AND tenant_id = $2
`
	sqlInsertMembership = `
INSERT INTO memberships (
    id, principal_id, tenant_id, scope_kind, scope_id, relation, state,
    granted_at, granted_by, revoked_at, revoked_by, version)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULL, NULL, $10)
`
	sqlInsertExternalIdentity = `
INSERT INTO external_identities (
    id, authority, principal_id, tenant_id, state, external_key,
    key_version, external_key_index, identity_hash, first_seen_at,
    last_seen_at, version)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
`
	sqlSelectExternalIdentityByIndex = `
SELECT id, authority, principal_id, tenant_id, state, external_key,
       key_version, external_key_index, identity_hash, first_seen_at,
       last_seen_at, version
    FROM external_identities
    WHERE authority = $1 AND external_key_index = $2 AND tenant_id = $3
`
	sqlUpdateExternalIdentityState = `
UPDATE external_identities
    SET state = $2, identity_hash = $3, last_seen_at = $4, version = version + 1
    WHERE id = $1 AND tenant_id = $5
`
	sqlTouchExternalIdentity = `
UPDATE external_identities
    SET last_seen_at = $2, version = version + 1
    WHERE id = $1 AND tenant_id = $3
`
	sqlInsertSession = `
INSERT INTO sessions (
    id, principal_id, tenant_id, basis, trust, started_at, expires_at,
    revoked_at, version)
    VALUES ($1, $2, $3, $4, $5, $6, $7, NULL, $8)
`
	sqlSelectSession = `
SELECT id, principal_id, tenant_id, basis, trust, started_at, expires_at,
       revoked_at, version
    FROM sessions WHERE id = $1 AND tenant_id = $2
`
	sqlRevokeSession = `
UPDATE sessions
    SET revoked_at = $2, version = version + 1
    WHERE id = $1 AND tenant_id = $3 AND revoked_at IS NULL
`
	sqlSelectMemberships = `
SELECT id, principal_id, tenant_id, scope_kind, scope_id, relation, state,
       granted_at, granted_by, revoked_at, revoked_by, version
    FROM memberships
    WHERE principal_id = $1 AND scope_kind = $2 AND tenant_id = $3
`
	sqlUpdateMembershipRevoked = `
UPDATE memberships
    SET state = 'revoked', revoked_at = $2, revoked_by = $3, version = version + 1
    WHERE id = $1 AND tenant_id = $4 AND state = 'active'
`
	sqlInsertGrant = `
INSERT INTO access_grants (
    id, subject_shape, subject_principal, subject_principal_kind,
    subject_relation, subject_scope_kind, action, resource_shape,
    resource_tenant, resource_value, compatibility, granted_by, granted_at,
    revoked_at, version)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, NULL, $14)
`
	sqlSelectActiveGrants = `
SELECT id, subject_shape, subject_principal, subject_principal_kind,
       subject_relation, subject_scope_kind, action, resource_shape,
       resource_tenant, resource_value, compatibility, granted_by,
       granted_at, version
    FROM access_grants
    WHERE revoked_at IS NULL AND (resource_tenant = $1 OR resource_tenant IS NULL)
`
	sqlRevokeGrant = `
UPDATE access_grants
    SET revoked_at = $2, version = version + 1
    WHERE id = $1 AND revoked_at IS NULL
        AND (resource_tenant = $3 OR resource_tenant IS NULL)
`
	sqlInsertSecurityEvent = `
INSERT INTO security_events (
    id, occurred_at, kind, principal_id, tenant_id, decision_reason, details)
    VALUES ($1, $2, $3, $4, $5, $6, $7)
`
	sqlSelectSecurityEvents = `
SELECT id, occurred_at, kind, principal_id, tenant_id, decision_reason, details
    FROM security_events WHERE tenant_id = $1 ORDER BY occurred_at DESC, id DESC
`
	sqlPruneSecurityEvents = `
DELETE FROM security_events WHERE occurred_at < $1
`
)

// Store is the identity domain's PostgreSQL store over the shared pool.
// The zero value is not usable; New constructs it.
type Store struct {
	pool *persistence.Pool
}

// New constructs the identity store. A nil pool is a construction fault.
func New(pool *persistence.Pool) (*Store, error) {
	if pool == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilPool, detailNilPool)
	}
	return &Store{pool: pool}, nil
}

// secured requires the security context, stamps the context for the
// transaction it is about to open, and returns both. A request without a
// security context is unauthenticated, and unauthenticated is denied before
// any SQL runs.
func secured(ctx context.Context) (context.Context, identitymodel.SecurityContext, error) {
	sec, err := identitymodel.RequireContext(ctx)
	if err != nil {
		return ctx, identitymodel.SecurityContext{}, faults.Wrap(err, faults.CategoryAuthorization, codeNoContext, detailNoContext)
	}
	stamp := persistence.Stamp{
		TenantID:    sec.Tenant().String(),
		PrincipalID: sec.Principal().String(),
		ActorKind:   string(sec.Kind()),
	}
	return persistence.WithStamp(ctx, stamp), sec, nil
}

// securedService is secured plus the write-surface guard: the row-level
// security policies grant the insert surfaces to service actors only, and
// the store refuses a non-service context with the clean authorization
// fault before any SQL runs — the database's denial underneath stays the
// second wall, not the caller's only answer.
func securedService(ctx context.Context) (context.Context, identitymodel.SecurityContext, error) {
	ctx, sec, err := secured(ctx)
	if err != nil {
		return ctx, sec, err
	}
	if sec.Kind() != identitymodel.KindService {
		return ctx, sec, faults.New(faults.CategoryAuthorization, codeDenied, detailDenied)
	}
	return ctx, sec, nil
}

// Tenant loads one tenant record.
func (s *Store) Tenant(ctx context.Context, id identitymodel.TenantID) (identitymodel.Tenant, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.Tenant{}, err
	}
	ctx, _, err := secured(ctx)
	if err != nil {
		return identitymodel.Tenant{}, err
	}
	var out identitymodel.Tenant
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		var scanned pgtype.UUID
		if err := r.QueryRow(ctx, sqlSelectTenant, uuidArg(id)).Scan(&scanned, &out.CreatedAt, &out.Version); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return identitymodel.ErrTenantNotFound
			}
			return err
		}
		out.ID = identitymodel.TenantID(scanned.Bytes)
		return nil
	})
	if err != nil {
		return identitymodel.Tenant{}, wrapStore(err)
	}
	return out, nil
}

// CreatePrincipal stores one principal record and the inhabitant membership
// that binds it to its tenant, in one transaction: a principal exists in its
// tenant or not at all.
func (s *Store) CreatePrincipal(ctx context.Context, rec identitymodel.Principal) (identitymodel.Principal, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.Principal{}, err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return identitymodel.Principal{}, err
	}
	if rec.Tenant != sec.Tenant() {
		return identitymodel.Principal{}, wrongTenant()
	}
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		if _, err := r.Exec(ctx, sqlInsertPrincipal,
			uuidArg(rec.ID), string(rec.Kind), uuidArg(rec.Tenant),
			rec.CreatedAt, rec.UpdatedAt, rec.Version); err != nil {
			if isUniqueViolation(err) {
				return identitymodel.ErrPrincipalExists
			}
			return err
		}
		membership := identitymodel.Membership{
			ID:        identitymodel.NewMembershipID(),
			Principal: rec.ID,
			Tenant:    rec.Tenant,
			ScopeKind: identitymodel.ScopeTenant,
			ScopeID:   rec.Tenant,
			Relation:  identitymodel.RelationInhabitant,
			State:     identitymodel.MembershipActive,
			GrantedAt: rec.CreatedAt,
			Version:   1,
		}
		if _, err := r.Exec(ctx, sqlInsertMembership,
			uuidArg(membership.ID), uuidArg(membership.Principal),
			uuidArg(membership.Tenant), string(membership.ScopeKind),
			uuidArg(membership.ScopeID), string(membership.Relation),
			string(membership.State), membership.GrantedAt,
			nullableUUID(membership.GrantedBy), membership.Version); err != nil {
			if isUniqueViolation(err) {
				return identitymodel.ErrMembershipExists
			}
			return err
		}
		return nil
	})
	if err != nil {
		return identitymodel.Principal{}, wrapStore(err)
	}
	return rec, nil
}

// Principal loads one principal record in the security context's tenant.
func (s *Store) Principal(ctx context.Context, id identitymodel.PrincipalID) (identitymodel.Principal, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.Principal{}, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return identitymodel.Principal{}, err
	}
	var out identitymodel.Principal
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		scanned, err := scanPrincipal(r.QueryRow(ctx, sqlSelectPrincipal, uuidArg(id), uuidArg(sec.Tenant())))
		if err != nil {
			return err
		}
		out = scanned
		return nil
	})
	if err != nil {
		return identitymodel.Principal{}, wrapStore(err)
	}
	return out, nil
}

// RegisterPrincipal stores one principal record, its inhabitant membership
// and its first sealed external identity in one transaction: the trio exists
// together or not at all, so a first-contact resolution can never strand an
// unreachable principal. The identity service's find-or-create calls this;
// the separate CreatePrincipal and RegisterExternalIdentity operations
// remain for flows that own only one half.
func (s *Store) RegisterPrincipal(ctx context.Context, principal identitymodel.Principal, external identitymodel.ExternalIdentity) (identitymodel.Principal, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.Principal{}, err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return identitymodel.Principal{}, err
	}
	if principal.Tenant != sec.Tenant() || external.Tenant != sec.Tenant() {
		return identitymodel.Principal{}, wrongTenant()
	}
	if external.Principal != principal.ID {
		return identitymodel.Principal{}, faults.New(faults.CategoryValidation, codeExternalMismatch, detailExternalMismatch)
	}
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		if _, err := r.Exec(ctx, sqlInsertPrincipal,
			uuidArg(principal.ID), string(principal.Kind), uuidArg(principal.Tenant),
			principal.CreatedAt, principal.UpdatedAt, principal.Version); err != nil {
			if isUniqueViolation(err) {
				return identitymodel.ErrPrincipalExists
			}
			return err
		}
		membership := identitymodel.Membership{
			ID:        identitymodel.NewMembershipID(),
			Principal: principal.ID,
			Tenant:    principal.Tenant,
			ScopeKind: identitymodel.ScopeTenant,
			ScopeID:   principal.Tenant,
			Relation:  identitymodel.RelationInhabitant,
			State:     identitymodel.MembershipActive,
			GrantedAt: principal.CreatedAt,
			Version:   1,
		}
		if _, err := r.Exec(ctx, sqlInsertMembership,
			uuidArg(membership.ID), uuidArg(membership.Principal),
			uuidArg(membership.Tenant), string(membership.ScopeKind),
			uuidArg(membership.ScopeID), string(membership.Relation),
			string(membership.State), membership.GrantedAt,
			nullableUUID(membership.GrantedBy), membership.Version); err != nil {
			if isUniqueViolation(err) {
				return identitymodel.ErrMembershipExists
			}
			return err
		}
		if _, err := r.Exec(ctx, sqlInsertExternalIdentity,
			uuidArg(external.ID), string(external.Authority), uuidArg(external.Principal),
			uuidArg(external.Tenant), string(external.State), external.KeyCiphertext,
			external.KeyVersion, external.KeyIndex[:], nullableBytes(external.IdentityHash),
			external.FirstSeenAt, external.LastSeenAt, external.Version); err != nil {
			if isUniqueOn(err, constraintExternalIndex) {
				return identitymodel.ErrExternalIdentityExists
			}
			return err
		}
		return nil
	})
	if err != nil {
		return identitymodel.Principal{}, wrapStore(err)
	}
	return principal, nil
}

// codeExternalMismatch and its detail guard the atomic registration's own
// shape: the external identity must name the principal it arrives with.
const (
	codeExternalMismatch   = "IDENT-EXTERNAL-MISMATCH"
	detailExternalMismatch = "the external identity does not name the principal it arrives with"
)

// constraintExternalIndex is the external identities' (authority, blind
// index) uniqueness constraint, pinned so the exists sentinel maps exactly.
const constraintExternalIndex = "external_identities_authority_index"

// RegisterExternalIdentity stores one sealed external identity record.
func (s *Store) RegisterExternalIdentity(ctx context.Context, rec identitymodel.ExternalIdentity) (identitymodel.ExternalIdentity, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.ExternalIdentity{}, err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return identitymodel.ExternalIdentity{}, err
	}
	if rec.Tenant != sec.Tenant() {
		return identitymodel.ExternalIdentity{}, wrongTenant()
	}
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		if _, err := r.Exec(ctx, sqlInsertExternalIdentity,
			uuidArg(rec.ID), string(rec.Authority), uuidArg(rec.Principal),
			uuidArg(rec.Tenant), string(rec.State), rec.KeyCiphertext,
			rec.KeyVersion, rec.KeyIndex[:], nullableBytes(rec.IdentityHash),
			rec.FirstSeenAt, rec.LastSeenAt, rec.Version); err != nil {
			if isUniqueViolation(err) {
				return identitymodel.ErrExternalIdentityExists
			}
			return err
		}
		return nil
	})
	if err != nil {
		return identitymodel.ExternalIdentity{}, wrapStore(err)
	}
	return rec, nil
}

// ResolveExternalIndex finds one external identity by exact match on its
// blind index.
func (s *Store) ResolveExternalIndex(ctx context.Context, authority identitymodel.ExternalAuthority, index identitymodel.BlindIndex) (identitymodel.ExternalIdentity, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.ExternalIdentity{}, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return identitymodel.ExternalIdentity{}, err
	}
	var out identitymodel.ExternalIdentity
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		scanned, err := scanExternalIdentity(r.QueryRow(ctx, sqlSelectExternalIdentityByIndex,
			string(authority), index[:], uuidArg(sec.Tenant())))
		if err != nil {
			return err
		}
		out = scanned
		return nil
	})
	if err != nil {
		return identitymodel.ExternalIdentity{}, wrapStore(err)
	}
	return out, nil
}

// SetExternalIdentityState changes an external identity record's state and
// continuity signal: identity discontinuity is a state change, never a
// deletion.
func (s *Store) SetExternalIdentityState(ctx context.Context, id identitymodel.ExternalID, state identitymodel.ExternalIdentityState, identityHash []byte, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return err
	}
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		affected, err := r.Exec(ctx, sqlUpdateExternalIdentityState,
			uuidArg(id), string(state), nullableBytes(identityHash), at, uuidArg(sec.Tenant()))
		if err != nil {
			return err
		}
		if affected == 0 {
			return identitymodel.ErrExternalIdentityNotFound
		}
		return nil
	})
	if err != nil {
		return wrapStore(err)
	}
	return nil
}

// TouchExternalIdentity records the last time the external identity
// resolved.
func (s *Store) TouchExternalIdentity(ctx context.Context, id identitymodel.ExternalID, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return err
	}
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		affected, err := r.Exec(ctx, sqlTouchExternalIdentity, uuidArg(id), at, uuidArg(sec.Tenant()))
		if err != nil {
			return err
		}
		if affected == 0 {
			return identitymodel.ErrExternalIdentityNotFound
		}
		return nil
	})
	if err != nil {
		return wrapStore(err)
	}
	return nil
}

// StartSession stores one session record.
func (s *Store) StartSession(ctx context.Context, rec identitymodel.Session) (identitymodel.Session, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.Session{}, err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return identitymodel.Session{}, err
	}
	if rec.Tenant != sec.Tenant() {
		return identitymodel.Session{}, wrongTenant()
	}
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		if _, err := r.Exec(ctx, sqlInsertSession,
			uuidArg(rec.ID), uuidArg(rec.Principal), uuidArg(rec.Tenant),
			string(rec.Basis), string(rec.Trust), rec.StartedAt,
			rec.ExpiresAt, rec.Version); err != nil {
			if isUniqueViolation(err) {
				return identitymodel.ErrSessionExists
			}
			return err
		}
		return nil
	})
	if err != nil {
		return identitymodel.Session{}, wrapStore(err)
	}
	return rec, nil
}

// Session loads one session record. A session is readable by its principal
// or by a service principal; a student asking for another student's session
// receives the same not-found sentinel as asking for one that never
// existed.
func (s *Store) Session(ctx context.Context, id identitymodel.SessionID) (identitymodel.Session, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.Session{}, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return identitymodel.Session{}, err
	}
	var out identitymodel.Session
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		scanned, err := scanSession(r.QueryRow(ctx, sqlSelectSession, uuidArg(id), uuidArg(sec.Tenant())))
		if err != nil {
			return err
		}
		if sec.Kind() != identitymodel.KindService && scanned.Principal != sec.Principal() {
			return identitymodel.ErrSessionNotFound
		}
		out = scanned
		return nil
	})
	if err != nil {
		return identitymodel.Session{}, wrapStore(err)
	}
	return out, nil
}

// RevokeSession revokes one session: effective from the next read, recorded
// forever.
func (s *Store) RevokeSession(ctx context.Context, id identitymodel.SessionID, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return err
	}
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		affected, err := r.Exec(ctx, sqlRevokeSession, uuidArg(id), at, uuidArg(sec.Tenant()))
		if err != nil {
			return err
		}
		if affected == 0 {
			return identitymodel.ErrSessionNotFound
		}
		return nil
	})
	if err != nil {
		return wrapStore(err)
	}
	return nil
}

// GrantMembership stores one membership record.
func (s *Store) GrantMembership(ctx context.Context, rec identitymodel.Membership) (identitymodel.Membership, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.Membership{}, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return identitymodel.Membership{}, err
	}
	if rec.Tenant != sec.Tenant() {
		return identitymodel.Membership{}, wrongTenant()
	}
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		if _, err := r.Exec(ctx, sqlInsertMembership,
			uuidArg(rec.ID), uuidArg(rec.Principal), uuidArg(rec.Tenant),
			string(rec.ScopeKind), uuidArg(rec.ScopeID), string(rec.Relation),
			string(rec.State), rec.GrantedAt, nullableUUID(rec.GrantedBy),
			rec.Version); err != nil {
			if isUniqueViolation(err) {
				return identitymodel.ErrMembershipExists
			}
			return err
		}
		return nil
	})
	if err != nil {
		return identitymodel.Membership{}, wrapStore(err)
	}
	return rec, nil
}

// Memberships lists one principal's memberships in scopes of one kind,
// scoped by the security context's tenant.
func (s *Store) Memberships(ctx context.Context, principal identitymodel.PrincipalID, scope identitymodel.ScopeKind) ([]identitymodel.Membership, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	var out []identitymodel.Membership
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlSelectMemberships, uuidArg(principal), string(scope), uuidArg(sec.Tenant()))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			membership, scanErr := scanMembership(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, membership)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// RevokeMembership revokes one membership: effective from the next decision,
// recorded forever.
func (s *Store) RevokeMembership(ctx context.Context, id identitymodel.MembershipID, at time.Time, by identitymodel.PrincipalID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return err
	}
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		affected, err := r.Exec(ctx, sqlUpdateMembershipRevoked,
			uuidArg(id), at, uuidArg(by), uuidArg(sec.Tenant()))
		if err != nil {
			return err
		}
		if affected == 0 {
			return identitymodel.ErrMembershipNotFound
		}
		return nil
	})
	if err != nil {
		return wrapStore(err)
	}
	return nil
}

// AppendGrant stores one access-grant record.
func (s *Store) AppendGrant(ctx context.Context, rec identitymodel.AccessGrant) (identitymodel.AccessGrant, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.AccessGrant{}, err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return identitymodel.AccessGrant{}, err
	}
	if !rec.ResourceTenant.IsZero() && rec.ResourceTenant != sec.Tenant() {
		return identitymodel.AccessGrant{}, wrongTenant()
	}
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		// The optional vocabulary fields ride as SQL NULLs when the grant's
		// shape does not use them; the record's own Validate already proved
		// the fields its shape requires are present.
		var subjectKind, subjectRelation, subjectScope, resourceValue any
		if rec.SubjectPrincipalKind != "" {
			subjectKind = string(rec.SubjectPrincipalKind)
		}
		if rec.SubjectRelation != "" {
			subjectRelation = string(rec.SubjectRelation)
		}
		if rec.SubjectScopeKind != "" {
			subjectScope = string(rec.SubjectScopeKind)
		}
		if rec.ResourceValue != "" {
			resourceValue = rec.ResourceValue
		}
		if _, err := r.Exec(ctx, sqlInsertGrant,
			uuidArg(rec.ID), string(rec.SubjectShape),
			nullableUUID(rec.SubjectPrincipal), subjectKind, subjectRelation,
			subjectScope, string(rec.Action), string(rec.ResourceShape),
			nullableTenant(rec.ResourceTenant), resourceValue,
			string(rec.Compatibility), nullableUUID(rec.GrantedBy),
			rec.GrantedAt, rec.Version); err != nil {
			if isUniqueViolation(err) {
				return identitymodel.ErrGrantExists
			}
			return err
		}
		return nil
	})
	if err != nil {
		return identitymodel.AccessGrant{}, wrapStore(err)
	}
	return rec, nil
}

// Grants lists the active grants whose resource tenant matches, or whose
// resource is platform-level by design: the grant table the decision engine
// reads per request, with no cache.
func (s *Store) Grants(ctx context.Context, tenant identitymodel.TenantID) ([]identitymodel.AccessGrant, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if tenant != sec.Tenant() {
		return nil, wrongTenant()
	}
	var out []identitymodel.AccessGrant
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlSelectActiveGrants, uuidArg(tenant))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			grant, scanErr := scanGrant(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, grant)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// RevokeGrant revokes one grant: effective from the next decision, recorded
// forever.
func (s *Store) RevokeGrant(ctx context.Context, id identitymodel.GrantID, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return err
	}
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		affected, err := r.Exec(ctx, sqlRevokeGrant, uuidArg(id), at, uuidArg(sec.Tenant()))
		if err != nil {
			return err
		}
		if affected == 0 {
			return identitymodel.ErrGrantNotFound
		}
		return nil
	})
	if err != nil {
		return wrapStore(err)
	}
	return nil
}

// AppendSecurityEvent appends one security event to the audit trail.
func (s *Store) AppendSecurityEvent(ctx context.Context, rec identitymodel.SecurityEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if rec.Tenant != sec.Tenant() {
		return wrongTenant()
	}
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		if _, err := r.Exec(ctx, sqlInsertSecurityEvent,
			uuidArg(rec.ID), rec.OccurredAt, string(rec.Kind),
			nullableUUID(rec.Principal), uuidArg(rec.Tenant),
			nullableReason(rec.Reason), rec.Details); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return wrapStore(err)
	}
	return nil
}

// SecurityEvents lists the audit trail's events for one tenant, the
// monitoring read Stage 19 will consume. Service contexts only: the audit
// trail is the repudiation defence, and its readers are the platform's own.
func (s *Store) SecurityEvents(ctx context.Context, tenant identitymodel.TenantID) ([]identitymodel.SecurityEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if sec.Kind() != identitymodel.KindService {
		return nil, faults.New(faults.CategoryAuthorization, codeDenied, detailDenied)
	}
	if tenant != sec.Tenant() {
		return nil, wrongTenant()
	}
	var out []identitymodel.SecurityEvent
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlSelectSecurityEvents, uuidArg(tenant))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				id        pgtype.UUID
				kind      string
				principal *pgtype.UUID
				tenantID  pgtype.UUID
				reason    *string
				details   string
			)
			event := identitymodel.SecurityEvent{}
			if err := rows.Scan(&id, &event.OccurredAt, &kind, &principal, &tenantID, &reason, &details); err != nil {
				return err
			}
			event.ID = identitymodel.EventID(id.Bytes)
			event.Kind = identitymodel.EventKind(kind)
			event.Tenant = identitymodel.TenantID(tenantID.Bytes)
			event.Details = details
			if principal != nil && principal.Valid {
				event.Principal = identitymodel.PrincipalID(principal.Bytes)
			}
			if reason != nil {
				event.Reason = identitymodel.ReasonCode(*reason)
			}
			out = append(out, event)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// PruneSecurityEvents removes security events that occurred strictly before
// the cutoff and returns how many. Service contexts only — the audit
// trail's retention pruning is the platform's own, and the store refuses a
// non-service context with the clean authorization fault before any SQL
// runs — while the tenant scoping rides the row-level security wall
// underneath: the statement carries only the cutoff, and the stamp the
// secured service context wrote confines the delete to the asking
// tenant's rows.
func (s *Store) PruneSecurityEvents(ctx context.Context, before time.Time) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	ctx, _, err := securedService(ctx)
	if err != nil {
		return 0, err
	}
	var removed int64
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		affected, err := r.Exec(ctx, sqlPruneSecurityEvents, before)
		if err != nil {
			return err
		}
		removed = affected
		return nil
	})
	if err != nil {
		return 0, wrapStore(err)
	}
	return removed, nil
}

// scanPrincipal scans one principal row.
func scanPrincipal(row pgx.Row) (identitymodel.Principal, error) {
	var (
		id        pgtype.UUID
		kind      string
		tenant    pgtype.UUID
		createdAt time.Time
		updatedAt time.Time
		version   int64
	)
	if err := row.Scan(&id, &kind, &tenant, &createdAt, &updatedAt, &version); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return identitymodel.Principal{}, identitymodel.ErrPrincipalNotFound
		}
		return identitymodel.Principal{}, err
	}
	return identitymodel.Principal{
		ID:        identitymodel.PrincipalID(id.Bytes),
		Kind:      identitymodel.PrincipalKind(kind),
		Tenant:    identitymodel.TenantID(tenant.Bytes),
		CreatedAt: createdAt,
		UpdatedAt: updatedAt,
		Version:   version,
	}, nil
}

// scanExternalIdentity scans one external identity row.
func scanExternalIdentity(row pgx.Row) (identitymodel.ExternalIdentity, error) {
	var (
		id           pgtype.UUID
		authority    string
		principal    pgtype.UUID
		tenant       pgtype.UUID
		state        string
		key          []byte
		keyVersion   int
		keyIndex     []byte
		identityHash []byte
		firstSeen    time.Time
		lastSeen     time.Time
		version      int64
	)
	if err := row.Scan(&id, &authority, &principal, &tenant, &state, &key,
		&keyVersion, &keyIndex, &identityHash, &firstSeen, &lastSeen, &version); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return identitymodel.ExternalIdentity{}, identitymodel.ErrExternalIdentityNotFound
		}
		return identitymodel.ExternalIdentity{}, err
	}
	var index identitymodel.BlindIndex
	copy(index[:], keyIndex)
	return identitymodel.ExternalIdentity{
		ID:            identitymodel.ExternalID(id.Bytes),
		Authority:     identitymodel.ExternalAuthority(authority),
		Principal:     identitymodel.PrincipalID(principal.Bytes),
		Tenant:        identitymodel.TenantID(tenant.Bytes),
		State:         identitymodel.ExternalIdentityState(state),
		KeyCiphertext: key,
		KeyVersion:    keyVersion,
		KeyIndex:      index,
		IdentityHash:  identityHash,
		FirstSeenAt:   firstSeen,
		LastSeenAt:    lastSeen,
		Version:       version,
	}, nil
}

// scanSession scans one session row.
func scanSession(row pgx.Row) (identitymodel.Session, error) {
	var (
		id        pgtype.UUID
		principal pgtype.UUID
		tenant    pgtype.UUID
		basis     string
		trust     string
		startedAt time.Time
		expiresAt time.Time
		revokedAt *time.Time
		version   int64
	)
	if err := row.Scan(&id, &principal, &tenant, &basis, &trust, &startedAt,
		&expiresAt, &revokedAt, &version); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return identitymodel.Session{}, identitymodel.ErrSessionNotFound
		}
		return identitymodel.Session{}, err
	}
	out := identitymodel.Session{
		ID:        identitymodel.SessionID(id.Bytes),
		Principal: identitymodel.PrincipalID(principal.Bytes),
		Tenant:    identitymodel.TenantID(tenant.Bytes),
		Basis:     identitymodel.Basis(basis),
		Trust:     identitymodel.Trust(trust),
		StartedAt: startedAt,
		ExpiresAt: expiresAt,
		Version:   version,
	}
	if revokedAt != nil {
		out.RevokedAt = *revokedAt
	}
	return out, nil
}

// scanMembership scans one membership row.
func scanMembership(row pgx.Row) (identitymodel.Membership, error) {
	var (
		id        pgtype.UUID
		principal pgtype.UUID
		tenant    pgtype.UUID
		scopeKind string
		scopeID   pgtype.UUID
		relation  string
		state     string
		grantedAt time.Time
		grantedBy *pgtype.UUID
		revokedAt *time.Time
		revokedBy *pgtype.UUID
		version   int64
	)
	if err := row.Scan(&id, &principal, &tenant, &scopeKind, &scopeID,
		&relation, &state, &grantedAt, &grantedBy, &revokedAt, &revokedBy,
		&version); err != nil {
		return identitymodel.Membership{}, err
	}
	out := identitymodel.Membership{
		ID:        identitymodel.MembershipID(id.Bytes),
		Principal: identitymodel.PrincipalID(principal.Bytes),
		Tenant:    identitymodel.TenantID(tenant.Bytes),
		ScopeKind: identitymodel.ScopeKind(scopeKind),
		ScopeID:   identitymodel.TenantID(scopeID.Bytes),
		Relation:  identitymodel.Relation(relation),
		State:     identitymodel.MembershipState(state),
		GrantedAt: grantedAt,
		Version:   version,
	}
	if grantedBy != nil && grantedBy.Valid {
		out.GrantedBy = identitymodel.PrincipalID(grantedBy.Bytes)
	}
	if revokedAt != nil {
		out.RevokedAt = *revokedAt
	}
	if revokedBy != nil && revokedBy.Valid {
		out.RevokedBy = identitymodel.PrincipalID(revokedBy.Bytes)
	}
	return out, nil
}

// scanGrant scans one access grant row.
func scanGrant(row pgx.Row) (identitymodel.AccessGrant, error) {
	var (
		id               pgtype.UUID
		subjectShape     string
		subjectPrincipal *pgtype.UUID
		subjectKind      *string
		subjectRelation  *string
		subjectScope     *string
		action           string
		resourceShape    string
		resourceTenant   *pgtype.UUID
		resourceValue    *string
		compatibility    string
		grantedBy        *pgtype.UUID
		grantedAt        time.Time
		version          int64
	)
	if err := row.Scan(&id, &subjectShape, &subjectPrincipal, &subjectKind,
		&subjectRelation, &subjectScope, &action, &resourceShape,
		&resourceTenant, &resourceValue, &compatibility, &grantedBy,
		&grantedAt, &version); err != nil {
		return identitymodel.AccessGrant{}, err
	}
	out := identitymodel.AccessGrant{
		ID:            identitymodel.GrantID(id.Bytes),
		SubjectShape:  identitymodel.GrantShape(subjectShape),
		Action:        identitymodel.Action(action),
		ResourceShape: identitymodel.ResourceShape(resourceShape),
		Compatibility: identitymodel.GrantCompatibility(compatibility),
		GrantedAt:     grantedAt,
		Version:       version,
	}
	if subjectPrincipal != nil && subjectPrincipal.Valid {
		out.SubjectPrincipal = identitymodel.PrincipalID(subjectPrincipal.Bytes)
	}
	if subjectKind != nil {
		out.SubjectPrincipalKind = identitymodel.PrincipalKind(*subjectKind)
	}
	if subjectRelation != nil {
		out.SubjectRelation = identitymodel.Relation(*subjectRelation)
	}
	if subjectScope != nil {
		out.SubjectScopeKind = identitymodel.ScopeKind(*subjectScope)
	}
	if resourceTenant != nil && resourceTenant.Valid {
		out.ResourceTenant = identitymodel.TenantID(resourceTenant.Bytes)
	}
	if resourceValue != nil {
		out.ResourceValue = *resourceValue
	}
	if grantedBy != nil && grantedBy.Valid {
		out.GrantedBy = identitymodel.PrincipalID(grantedBy.Bytes)
	}
	return out, nil
}

// uuidArg converts a record identifier into the driver's uuid value.
func uuidArg(id [16]byte) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: true}
}

// nullableUUID converts a principal identifier into the driver's nullable
// uuid value.
func nullableUUID(id identitymodel.PrincipalID) any {
	if id.IsZero() {
		return nil
	}
	return uuidArg(id)
}

// nullableTenant converts a tenant identifier into the driver's nullable
// uuid value.
func nullableTenant(id identitymodel.TenantID) any {
	if id.IsZero() {
		return nil
	}
	return uuidArg(id)
}

// nullableBytes converts a hash into the driver's nullable bytea value.
func nullableBytes(hash []byte) any {
	if len(hash) == 0 {
		return nil
	}
	return hash
}

// nullableReason converts a decision reason into the driver's nullable text
// value.
func nullableReason(reason identitymodel.ReasonCode) any {
	if reason == "" {
		return nil
	}
	return string(reason)
}

// wrongTenant builds the wrong-tenant fault with its fixed detail.
func wrongTenant() error {
	return faults.New(faults.CategoryAuthorization, codeWrongTenant, detailWrongTenant)
}

// isUniqueViolation reports whether the error is PostgreSQL's
// unique-constraint violation anywhere in its chain.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == codePGUniqueViolation
}

// isUniqueOn reports whether the error is PostgreSQL's unique-constraint
// violation for the named constraint anywhere in its chain, so the exists
// sentinels map exactly the constraint they mean.
func isUniqueOn(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == codePGUniqueViolation && pgErr.ConstraintName == constraint
}

// wrapStore passes the identitymodel sentinels, the caller's context
// cancellation and every already-classified fault through verbatim,
// translates database-named failures through the persistence table (the one
// place SQLSTATEs become the shared fault model), and wraps every other
// failure as a dependency fault with a fixed technical detail; the
// underlying error stays reachable through Unwrap only, never through the
// rendered text.
func wrapStore(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, identitymodel.ErrTenantNotFound) ||
		errors.Is(err, identitymodel.ErrPrincipalNotFound) ||
		errors.Is(err, identitymodel.ErrPrincipalExists) ||
		errors.Is(err, identitymodel.ErrExternalIdentityNotFound) ||
		errors.Is(err, identitymodel.ErrExternalIdentityExists) ||
		errors.Is(err, identitymodel.ErrSessionNotFound) ||
		errors.Is(err, identitymodel.ErrSessionExists) ||
		errors.Is(err, identitymodel.ErrMembershipNotFound) ||
		errors.Is(err, identitymodel.ErrMembershipExists) ||
		errors.Is(err, identitymodel.ErrGrantNotFound) ||
		errors.Is(err, identitymodel.ErrGrantExists) {
		return err
	}
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if translated := persistence.Translate(err); translated != err {
		return translated
	}
	return faults.Wrap(err, faults.CategoryDependency, codeStoreFault, detailStoreFault)
}
