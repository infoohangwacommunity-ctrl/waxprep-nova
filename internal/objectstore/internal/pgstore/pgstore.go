// Package pgstore implements the objectstore's PostgreSQL store: the
// objectmodel.Store contract over the shared persistence pool, with every
// statement in a named constant, every operation under the row-level
// security stamp, and every error funnelled through the shared fault model
// once. It implements the storage half of the Stage 08 substrate.
//
// It does not own: the byte plane (the providers), the authorization
// decision (the identity engine), the service's commit protocol (the parent
// package), or other owners' migrations. The store is the enforcement point
// at the metadata boundary: every operation requires a security context on
// the context.Context, refuses without one before any SQL runs, and the
// context it passes onward carries the stamp the persistence Runner writes
// into the transaction, so the database's row-level security policies
// enforce underneath what the contract enforces above — two walls, one
// answer.
//
// Transactions belong to the business operation, not to the store: every
// write receives the caller's persistence.Runner and runs only its own
// statements through it, so a commit that spans the blob reference count,
// the object record, its first version, the bindings and the transfer flip
// is one transaction the service owns. Reads that take no Runner open their
// own short transaction through the pool. Every statement carries its
// tenant predicate explicitly — a wrong-tenant read is not-found, and the
// row-level security wall underneath is the second wall, never the only
// one.
package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// Store fault codes, fixed technical identifiers.
const (
	codeNilPool        = "STORE-NIL-POOL"
	codeNoContext      = "STORE-NO-CONTEXT"
	codeNilRunner      = "STORE-NIL-RUNNER"
	codeWrongTenant    = "STORE-WRONG-TENANT"
	codeDenied         = "STORE-DENIED"
	codeObjectMismatch = "STORE-OBJECT-MISMATCH"
	codeStoreFault     = "STORE-STORE-FAULT"
)

// Fault details, fixed technical strings.
const (
	detailNilPool        = "a persistence pool is required; the object store runs through the shared Runner"
	detailNoContext      = "the request carries no security context; unauthenticated is denied, never defaulted"
	detailNilRunner      = "a transaction Runner is required; the object store writes inside the caller's transaction"
	detailWrongTenant    = "the request's tenant does not match the record's tenant; the tenant is resolved by the system, never claimed by the caller"
	detailDenied         = "the write surface is granted to service principals only"
	detailObjectMismatch = "the version or a binding does not name the object it arrives with"
	detailStoreFault     = "the object store operation failed"
)

// codePGUniqueViolation is PostgreSQL's unique-constraint SQLSTATE.
const codePGUniqueViolation = "23505"

// The pinned constraint names, so the exists sentinels map exactly the
// constraint they mean and no other unique violation can masquerade as one.
const (
	// constraintKindKey is the kind slug's unique constraint.
	constraintKindKey = "object_kinds_kind_key"
	// constraintVersionKey is the version chain's (object, number) primary
	// key.
	constraintVersionKey = "object_versions_pkey"
	// constraintAttachmentLive is the live-binding partial unique index.
	constraintAttachmentLive = "object_attachments_live"
)

// The store's statements, one named constant each. The tenant predicates
// ride with the statements; the row-level security policies underneath ride
// with the stamp. A read in the wrong tenant is indistinguishable from a
// read of a record that never existed.
const (
	sqlRegisterKind = `
INSERT INTO object_kinds (
    id, kind, metadata_schema, declared_indexes, max_size_bytes,
    media_families, multipart_threshold_bytes, default_policy_id,
    retention_class, state, created_by, created_at, updated_at)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
`
	sqlSelectKind = `
SELECT id, kind, metadata_schema, declared_indexes, max_size_bytes,
       media_families, multipart_threshold_bytes, default_policy_id,
       retention_class, state, created_by, created_at, updated_at
    FROM object_kinds WHERE kind = $1
`
	sqlSetKindState = `
UPDATE object_kinds SET state = $2, updated_at = $3 WHERE kind = $1
`
	// sqlReferenceBlobInsert is the dedup insert: the jobs store's
	// conflict-skip shape, so the first reference of a content address
	// creates the row and every later reference answers nothing here. The
	// record's own fields — the dedup identity, the size, the derived
	// provider key, the envelope key version, the state — are written on
	// insert only; re-references never rewrite them.
	sqlReferenceBlobInsert = `
INSERT INTO object_blobs (
    id, tenant_id, algorithm, hash, size, provider_key, key_version,
    refcount, state, first_seen_at, last_verified_at, updated_at)
    VALUES ($1, $2, $3, $4, $5, $6, $7, 1, $8, $9, $10, $11)
    ON CONFLICT (tenant_id, algorithm, hash) DO NOTHING
    RETURNING id, tenant_id, algorithm, hash, size, provider_key,
              key_version, refcount, state, first_seen_at, last_verified_at,
              updated_at
`
	// sqlReferenceBlobIncrement is the second half of the reference count's
	// arithmetic, run in the same caller transaction when the insert was
	// skipped. As its own statement it reads with a fresh command snapshot,
	// so a reference that raced the first reference's commit still finds the
	// newly committed row; the WHERE fence keeps the increment inside the
	// tenant's own identity.
	sqlReferenceBlobIncrement = `
UPDATE object_blobs
    SET refcount = refcount + 1, updated_at = $4
    WHERE tenant_id = $1 AND algorithm = $2 AND hash = $3
    RETURNING id, tenant_id, algorithm, hash, size, provider_key,
              key_version, refcount, state, first_seen_at, last_verified_at,
              updated_at
`
	sqlSelectBlob = `
SELECT id, tenant_id, algorithm, hash, size, provider_key, key_version,
       refcount, state, first_seen_at, last_verified_at, updated_at
    FROM object_blobs WHERE tenant_id = $1 AND algorithm = $2 AND hash = $3
`
	sqlReleaseBlob = `
UPDATE object_blobs
    SET refcount = refcount - 1, updated_at = $4
    WHERE tenant_id = $1 AND algorithm = $2 AND hash = $3 AND refcount > 0
`
	sqlSetBlobState = `
UPDATE object_blobs
    SET state = $4, updated_at = $5
    WHERE tenant_id = $1 AND algorithm = $2 AND hash = $3
`
	sqlTouchBlobVerified = `
UPDATE object_blobs
    SET last_verified_at = $4, updated_at = $4
    WHERE tenant_id = $1 AND algorithm = $2 AND hash = $3
`
	sqlBlobsForAudit = `
SELECT algorithm, hash FROM object_blobs
    WHERE tenant_id = $1 AND state = 'available'
    ORDER BY last_verified_at ASC, id ASC LIMIT $2
`
	sqlCountBlobReferences = `
SELECT count(*) FROM object_versions
    WHERE tenant_id = $1 AND blob_algorithm = $2 AND blob_hash = $3
`
	// sqlObjectsCitingBlob lists the distinct objects whose versions cite
	// one blob — the integrity fan-out's seed set, ordered so the walk is
	// deterministic.
	sqlObjectsCitingBlob = `
SELECT DISTINCT object_id FROM object_versions
    WHERE tenant_id = $1 AND blob_algorithm = $2 AND blob_hash = $3
    ORDER BY object_id
`
	// sqlTenantUsage counts the committed footprint: bytes over every blob
	// row of the tenant regardless of state, because quarantined and orphaned
	// bytes still occupy storage and the orphan class is transient
	// housekeeping, not a discount; objects and versions count their rows.
	sqlTenantUsage = `
SELECT
    (SELECT COALESCE(sum(size), 0) FROM object_blobs WHERE tenant_id = $1),
    (SELECT count(*) FROM object_records WHERE tenant_id = $1),
    (SELECT count(*) FROM object_versions WHERE tenant_id = $1)
`
	sqlCountBlobs = `
SELECT count(*) FROM object_blobs WHERE tenant_id = $1
`
	sqlInsertObject = `
INSERT INTO object_records (
    id, tenant_id, kind, owner_principal, current_state, current_version,
    created_at, updated_at)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
`
	// sqlInsertObjectVersion appends one immutable chain row. The size rides
	// the column's own default (the blob row owns the byte truth), the blob
	// reference is the pair present-or-absent shape the coupling CHECK
	// enforces, and the correction pointer rides NULL unless the reason is a
	// correction.
	sqlInsertObjectVersion = `
INSERT INTO object_versions (
    object_id, version_number, tenant_id, blob_algorithm, blob_hash,
    size_bytes, metadata, reason, corrects_version, actor, basis, correlation, created_at)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
`
	sqlSelectObject = `
SELECT id, tenant_id, kind, owner_principal, current_state, current_version,
       created_at, updated_at
    FROM object_records WHERE id = $1 AND tenant_id = $2
`
	// sqlAppendObjectVersionFence moves the current-version projection under
	// its fence and returns the updated record: the WHERE clause carries the
	// expected current number, so a concurrent append wins and the loser's
	// statement answers no rows — the stale fence the caller maps.
	sqlAppendObjectVersionFence = `
UPDATE object_records
    SET current_version = $3, updated_at = $4
    WHERE id = $1 AND tenant_id = $2 AND current_version = $5
    RETURNING id, tenant_id, kind, owner_principal, current_state,
              current_version, created_at, updated_at
`
	sqlSelectObjectVersion = `
SELECT object_id, version_number, tenant_id, blob_algorithm, blob_hash,
       size_bytes, metadata, reason, corrects_version, actor, basis,
       correlation, created_at
    FROM object_versions
    WHERE object_id = $1 AND version_number = $2 AND tenant_id = $3
`
	// sqlSelectCurrentVersion resolves the current version through the
	// record's own projection — the chain is the truth, the pointer is a
	// projection, and this statement is the one place they meet.
	sqlSelectCurrentVersion = `
SELECT object_id, version_number, tenant_id, blob_algorithm, blob_hash,
       size_bytes, metadata, reason, corrects_version, actor, basis,
       correlation, created_at
    FROM object_versions
    WHERE object_id = $1 AND tenant_id = $2
      AND version_number = (SELECT current_version FROM object_records
                            WHERE id = $1 AND tenant_id = $2)
`
	sqlListObjectsByKind = `
SELECT id, tenant_id, kind, owner_principal, current_state, current_version,
       created_at, updated_at
    FROM object_records
    WHERE tenant_id = $1 AND kind = $2 AND id > $3
    ORDER BY id ASC LIMIT $4
`
	sqlListObjectSample = `
SELECT id, tenant_id, kind, owner_principal, current_state, current_version,
       created_at, updated_at
    FROM object_records
    WHERE tenant_id = $1
    ORDER BY id ASC LIMIT $2
`
	sqlSetObjectState = `
UPDATE object_records
    SET current_state = $4, updated_at = $5
    WHERE id = $1 AND tenant_id = $2 AND current_state = $3
`
	sqlInsertAttachment = `
INSERT INTO object_attachments (
    id, tenant_id, anchor_kind, anchor_ref, object_id, role, visibility,
    binder, bound_at)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
`
	sqlDetachAttachment = `
UPDATE object_attachments
    SET detached_at = $3, detach_reason = $4
    WHERE id = $1 AND tenant_id = $2 AND detached_at IS NULL
`
	sqlDetachAllForObject = `
UPDATE object_attachments
    SET detached_at = $3, detach_reason = $4
    WHERE object_id = $1 AND tenant_id = $2 AND detached_at IS NULL
`
	// sqlSelectAttachmentsByObject lists one object's bindings in the order
	// they were made, the live ones ahead of the history — detached ones
	// last, each group by bound time with the identifier as the final
	// tiebreak so the order is deterministic.
	sqlSelectAttachmentsByObject = `
SELECT id, tenant_id, anchor_kind, anchor_ref, object_id, role, visibility,
       binder, bound_at, detached_at, detach_reason
    FROM object_attachments WHERE object_id = $1 AND tenant_id = $2
    ORDER BY (detached_at IS NOT NULL), bound_at, id
`
	sqlSelectAttachmentsByAnchor = `
SELECT id, tenant_id, anchor_kind, anchor_ref, object_id, role, visibility,
       binder, bound_at, detached_at, detach_reason
    FROM object_attachments
    WHERE tenant_id = $1 AND anchor_kind = $2 AND anchor_ref = $3
      AND detached_at IS NULL
    ORDER BY bound_at, id
`
	sqlInsertTransfer = `
INSERT INTO object_transfers (
    id, tenant_id, kind, owner_principal, object_id, direction,
    declared_size, declared_hash, provider_upload_id, state,
    staging_expires_at, created_at, updated_at)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
`
	sqlSelectTransfer = `
SELECT id, tenant_id, kind, owner_principal, object_id, direction,
       declared_size, declared_hash, provider_upload_id, state,
       staging_expires_at, created_at, updated_at
    FROM object_transfers WHERE id = $1 AND tenant_id = $2
`
	sqlSetTransferState = `
UPDATE object_transfers
    SET state = $4, updated_at = $5
    WHERE id = $1 AND tenant_id = $2 AND state = $3
`
	sqlExpiredStagingTransfers = `
SELECT id, tenant_id, kind, owner_principal, object_id, direction,
       declared_size, declared_hash, provider_upload_id, state,
       staging_expires_at, created_at, updated_at
    FROM object_transfers
    WHERE tenant_id = $1 AND state = 'staging' AND staging_expires_at < $2
    ORDER BY staging_expires_at ASC LIMIT $3
`
	sqlInsertIntegrityCheck = `
INSERT INTO object_integrity_checks (
    id, tenant_id, blob_id, check_type, outcome, checker, checked_at, detail)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
`
)

// Store is the objectstore's PostgreSQL store over the shared pool. The
// zero value is not usable; New constructs it.
type Store struct {
	pool *persistence.Pool
}

// New constructs the object store. A nil pool is a construction fault.
func New(pool *persistence.Pool) (*Store, error) {
	if pool == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilPool, detailNilPool)
	}
	return &Store{pool: pool}, nil
}

// secured requires the security context, stamps the context for the
// transaction it is about to open, and returns both. A request without a
// security context is unauthenticated, and unauthenticated is denied before
// any SQL runs — the isolation probe contract.
func secured(ctx context.Context) (context.Context, identity.SecurityContext, error) {
	sec, ok := identity.FromContext(ctx)
	if !ok {
		return ctx, identity.SecurityContext{}, faults.New(faults.CategoryValidation, codeNoContext, detailNoContext)
	}
	return persistence.WithStamp(ctx, identity.StampOf(sec)), sec, nil
}

// securedService is secured plus the write-surface guard: the row-level
// security policies grant the write surfaces to service actors only, and
// the store refuses a non-service context with the clean authorization
// fault before any SQL runs — the database's denial underneath stays the
// second wall, not the caller's only answer.
func securedService(ctx context.Context) (context.Context, identity.SecurityContext, error) {
	ctx, sec, err := secured(ctx)
	if err != nil {
		return ctx, sec, err
	}
	if sec.Kind() != identity.KindService {
		return ctx, sec, faults.New(faults.CategoryAuthorization, codeDenied, detailDenied)
	}
	return ctx, sec, nil
}

// notFound maps the driver's no-row answer to the operation's own
// not-found sentinel; every other scan failure passes through untouched.
// The reference-count insert deliberately does not use this: its no-row
// answer means the dedup identity already holds a row, not that anything
// is missing.
func notFound(err error, sentinel error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return sentinel
	}
	return err
}

// RegisterKind inserts one kind row — the blank check's mechanism: a later
// stage says what its objects are by registering data, never by adding
// tables. The slug already existing is ErrKindExists.
func (s *Store) RegisterKind(ctx context.Context, r persistence.Runner, rec objectmodel.KindRecord) (objectmodel.KindRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.KindRecord{}, err
	}
	ctx, _, err := securedService(ctx)
	if err != nil {
		return objectmodel.KindRecord{}, err
	}
	if r == nil {
		return objectmodel.KindRecord{}, nilRunner()
	}
	if _, err := r.Exec(ctx, sqlRegisterKind,
		uuidArg(rec.ID), string(rec.Kind), nullableJSON(rec.MetadataSchema),
		nullableJSON(rec.DeclaredIndexes), nullableSize(rec.MaxSizeBytes),
		nullableFamilies(rec.MediaFamilies), nullableSize(rec.MultipartHintBytes),
		nullablePolicy(rec.DefaultPolicyID), string(rec.RetentionClass),
		string(rec.State), uuidArg(rec.CreatedBy), rec.CreatedAt, rec.UpdatedAt); err != nil {
		if isUniqueOn(err, constraintKindKey) {
			return objectmodel.KindRecord{}, objectmodel.ErrKindExists
		}
		return objectmodel.KindRecord{}, wrapStore(err)
	}
	return rec, nil
}

// Kind loads one kind row by slug; an unknown slug is ErrKindNotFound. The
// kind registry's policy is the actor-kind wall: a non-service context sees
// no rows, and no rows is not-found.
func (s *Store) Kind(ctx context.Context, slug objectmodel.KindSlug) (objectmodel.KindRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.KindRecord{}, err
	}
	ctx, _, err := secured(ctx)
	if err != nil {
		return objectmodel.KindRecord{}, err
	}
	var out objectmodel.KindRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		scanned, scanErr := scanKind(r.QueryRow(ctx, sqlSelectKind, string(slug)))
		if scanErr != nil {
			return notFound(scanErr, objectmodel.ErrKindNotFound)
		}
		out = scanned
		return nil
	})
	if err != nil {
		return objectmodel.KindRecord{}, wrapStore(err)
	}
	return out, nil
}

// SetKindState records a kind's governance state: deprecation refuses new
// writes and leaves existing objects untouched. An unknown slug is
// ErrKindNotFound.
func (s *Store) SetKindState(ctx context.Context, r persistence.Runner, slug objectmodel.KindSlug, state objectmodel.KindState, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, _, err := securedService(ctx)
	if err != nil {
		return err
	}
	if r == nil {
		return nilRunner()
	}
	affected, err := r.Exec(ctx, sqlSetKindState, string(slug), string(state), at)
	if err != nil {
		return wrapStore(err)
	}
	if affected == 0 {
		return objectmodel.ErrKindNotFound
	}
	return nil
}

// ReferenceBlob inserts one blob row or raises the existing row's reference
// count, per-tenant dedup by content address, and reports whether the row
// was created. The created flag is the insert branch's own answer — never a
// refcount comparison, because a release to zero followed by a re-reference
// produces the same count as a first reference. The insert and, when the
// dedup identity already exists, the increment run inside the caller's
// transaction: a crash can leak an orphan, never a dangling reference.
func (s *Store) ReferenceBlob(ctx context.Context, r persistence.Runner, rec objectmodel.BlobRecord) (objectmodel.BlobRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.BlobRecord{}, false, err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return objectmodel.BlobRecord{}, false, err
	}
	if r == nil {
		return objectmodel.BlobRecord{}, false, nilRunner()
	}
	if rec.Tenant != sec.Tenant() {
		return objectmodel.BlobRecord{}, false, wrongTenant()
	}
	scanned, err := scanBlob(r.QueryRow(ctx, sqlReferenceBlobInsert,
		uuidArg(rec.ID), uuidArg(rec.Tenant), string(rec.Algorithm),
		rec.Hash.String(), rec.Size, rec.ProviderKey, rec.KeyVersion,
		string(rec.State), rec.FirstSeenAt, rec.LastVerified, rec.UpdatedAt))
	if err == nil {
		return scanned, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return objectmodel.BlobRecord{}, false, wrapStore(err)
	}
	// The dedup identity already holds a row: raise its count. The row's
	// own fields — the size, the derived key, the envelope key version —
	// were written by whoever created it and are never rewritten here.
	scanned, err = scanBlob(r.QueryRow(ctx, sqlReferenceBlobIncrement,
		uuidArg(rec.Tenant), string(rec.Algorithm), rec.Hash.String(), rec.UpdatedAt))
	if err != nil {
		return objectmodel.BlobRecord{}, false, wrapStore(err)
	}
	return scanned, false, nil
}

// Blob loads one blob row by its dedup identity; absence is
// ErrBlobNotFound.
func (s *Store) Blob(ctx context.Context, ref objectmodel.BlobRef) (objectmodel.BlobRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.BlobRecord{}, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return objectmodel.BlobRecord{}, err
	}
	if ref.Tenant != sec.Tenant() {
		return objectmodel.BlobRecord{}, wrongTenant()
	}
	var out objectmodel.BlobRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		scanned, scanErr := scanBlob(r.QueryRow(ctx, sqlSelectBlob,
			uuidArg(ref.Tenant), string(ref.Algorithm), ref.Hash.String()))
		if scanErr != nil {
			return notFound(scanErr, objectmodel.ErrBlobNotFound)
		}
		out = scanned
		return nil
	})
	if err != nil {
		return objectmodel.BlobRecord{}, wrapStore(err)
	}
	return out, nil
}

// ReleaseBlob lowers one blob row's reference count inside the caller's
// transaction. The count reaching zero is the orphan class — a
// classification, never a deletion — and a row that cannot be released
// (absent, or already at zero) is ErrBlobNotFound: absence and refusal are
// the same answer.
func (s *Store) ReleaseBlob(ctx context.Context, r persistence.Runner, ref objectmodel.BlobRef, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return err
	}
	if r == nil {
		return nilRunner()
	}
	if ref.Tenant != sec.Tenant() {
		return wrongTenant()
	}
	affected, err := r.Exec(ctx, sqlReleaseBlob,
		uuidArg(ref.Tenant), string(ref.Algorithm), ref.Hash.String(), at)
	if err != nil {
		return wrapStore(err)
	}
	if affected == 0 {
		return objectmodel.ErrBlobNotFound
	}
	return nil
}

// SetBlobState records one blob state change — quarantine on doubt,
// availability after verified repair, the orphan classification. Absence is
// ErrBlobNotFound.
func (s *Store) SetBlobState(ctx context.Context, r persistence.Runner, ref objectmodel.BlobRef, state objectmodel.BlobState, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return err
	}
	if r == nil {
		return nilRunner()
	}
	if ref.Tenant != sec.Tenant() {
		return wrongTenant()
	}
	affected, err := r.Exec(ctx, sqlSetBlobState,
		uuidArg(ref.Tenant), string(ref.Algorithm), ref.Hash.String(),
		string(state), at)
	if err != nil {
		return wrapStore(err)
	}
	if affected == 0 {
		return objectmodel.ErrBlobNotFound
	}
	return nil
}

// TouchBlobVerified stamps one blob's last-verified time: verified reads
// are integrity checks that pay rent. Absence is ErrBlobNotFound.
func (s *Store) TouchBlobVerified(ctx context.Context, r persistence.Runner, ref objectmodel.BlobRef, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return err
	}
	if r == nil {
		return nilRunner()
	}
	if ref.Tenant != sec.Tenant() {
		return wrongTenant()
	}
	affected, err := r.Exec(ctx, sqlTouchBlobVerified,
		uuidArg(ref.Tenant), string(ref.Algorithm), ref.Hash.String(), at)
	if err != nil {
		return wrapStore(err)
	}
	if affected == 0 {
		return objectmodel.ErrBlobNotFound
	}
	return nil
}

// BlobsForAudit returns the tenant's audit sample candidates: available
// blobs oldest-verified first, bounded by the limit. A non-positive limit
// is the empty sample.
func (s *Store) BlobsForAudit(ctx context.Context, tenant identity.TenantID, limit int) ([]objectmodel.BlobRef, error) {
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
	if limit <= 0 {
		return nil, nil
	}
	var out []objectmodel.BlobRef
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlBlobsForAudit, uuidArg(tenant), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var algorithm, hash string
			if err := rows.Scan(&algorithm, &hash); err != nil {
				return err
			}
			parsed, parseErr := objectmodel.ParseContentHash(hash)
			if parseErr != nil {
				return parseErr
			}
			out = append(out, objectmodel.BlobRef{
				Tenant:    tenant,
				Algorithm: objectmodel.HashAlgorithm(algorithm),
				Hash:      parsed,
			})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// CountBlobReferences recomputes one blob's reference count from the
// version rows that cite it — the drift check's ground truth, counted
// live at check time.
func (s *Store) CountBlobReferences(ctx context.Context, tenant identity.TenantID, ref objectmodel.BlobRef) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return 0, err
	}
	if tenant != sec.Tenant() || ref.Tenant != tenant {
		return 0, wrongTenant()
	}
	var count int
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, sqlCountBlobReferences,
			uuidArg(tenant), string(ref.Algorithm), ref.Hash.String()).Scan(&count)
	})
	if err != nil {
		return 0, wrapStore(err)
	}
	return count, nil
}

// ObjectsCitingBlob lists the distinct objects whose versions cite one
// blob — the integrity fan-out's seed set: the lifecycle seam walks the
// citing objects' live lineage edges to append one derivation.invalidated
// event per downstream derivation.
func (s *Store) ObjectsCitingBlob(ctx context.Context, tenant identity.TenantID, ref objectmodel.BlobRef) ([]objectmodel.ObjectID, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if tenant != sec.Tenant() || ref.Tenant != tenant {
		return nil, wrongTenant()
	}
	var out []objectmodel.ObjectID
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlObjectsCitingBlob,
			uuidArg(tenant), string(ref.Algorithm), ref.Hash.String())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id pgtype.UUID
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, objectmodel.ObjectID(id.Bytes))
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// TenantUsage counts one tenant's footprint from the blob and record
// tables for the quota checks: bytes over every blob row of the tenant —
// the committed footprint, because quarantined and orphaned bytes still
// occupy storage and the orphan class is transient housekeeping, not a
// discount — plus the object and version row counts. Never cached, never
// shared across tenants.
func (s *Store) TenantUsage(ctx context.Context, tenant identity.TenantID) (objectmodel.TenantUsage, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.TenantUsage{}, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return objectmodel.TenantUsage{}, err
	}
	if tenant != sec.Tenant() {
		return objectmodel.TenantUsage{}, wrongTenant()
	}
	var out objectmodel.TenantUsage
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, sqlTenantUsage, uuidArg(tenant)).
			Scan(&out.Bytes, &out.Objects, &out.Versions)
	})
	if err != nil {
		return objectmodel.TenantUsage{}, wrapStore(err)
	}
	return out, nil
}

// CountBlobs counts one tenant's blob rows — the dedup footprint. The
// table answers service actors only, and a foreign tenant's question sees
// the same nothing a missing row would show.
func (s *Store) CountBlobs(ctx context.Context, tenant identity.TenantID) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return 0, err
	}
	if tenant != sec.Tenant() {
		return 0, wrongTenant()
	}
	var count int64
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, sqlCountBlobs, uuidArg(tenant)).Scan(&count)
	})
	if err != nil {
		return 0, wrapStore(err)
	}
	return count, nil
}

// InsertObject creates one object record with its first version and its
// bindings in the caller's one transaction: the three exist together or
// not at all. The first version must name the object it arrives with and
// carry the record's own current number, and every binding must name the
// same object — a mismatch is a validation fault, never a silent split.
func (s *Store) InsertObject(ctx context.Context, r persistence.Runner, object objectmodel.ObjectRecord, version objectmodel.ObjectVersion, bindings []objectmodel.Attachment) (objectmodel.ObjectRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	if r == nil {
		return objectmodel.ObjectRecord{}, nilRunner()
	}
	if object.Tenant != sec.Tenant() || version.Tenant != sec.Tenant() {
		return objectmodel.ObjectRecord{}, wrongTenant()
	}
	if version.Object != object.ID || version.Version != object.CurrentVersion {
		return objectmodel.ObjectRecord{}, objectMismatch()
	}
	for _, binding := range bindings {
		if binding.Tenant != sec.Tenant() {
			return objectmodel.ObjectRecord{}, wrongTenant()
		}
		if binding.Object != object.ID {
			return objectmodel.ObjectRecord{}, objectMismatch()
		}
	}
	if _, err := r.Exec(ctx, sqlInsertObject,
		uuidArg(object.ID), uuidArg(object.Tenant), string(object.Kind),
		nullablePrincipal(object.Owner), string(object.State),
		object.CurrentVersion, object.CreatedAt, object.UpdatedAt); err != nil {
		return objectmodel.ObjectRecord{}, wrapStore(err)
	}
	if _, err := r.Exec(ctx, sqlInsertObjectVersion, versionArgs(version)...); err != nil {
		if isUniqueOn(err, constraintVersionKey) {
			return objectmodel.ObjectRecord{}, objectmodel.ErrVersionStale
		}
		return objectmodel.ObjectRecord{}, wrapStore(err)
	}
	for _, binding := range bindings {
		if _, err := r.Exec(ctx, sqlInsertAttachment, attachmentArgs(binding)...); err != nil {
			if isUniqueOn(err, constraintAttachmentLive) {
				return objectmodel.ObjectRecord{}, objectmodel.ErrAttachmentExists
			}
			return objectmodel.ObjectRecord{}, wrapStore(err)
		}
	}
	return object, nil
}

// Object loads one object record; a foreign tenant's object is
// indistinguishable from a missing one (ErrObjectNotFound).
func (s *Store) Object(ctx context.Context, tenant identity.TenantID, id objectmodel.ObjectID) (objectmodel.ObjectRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	if tenant != sec.Tenant() {
		return objectmodel.ObjectRecord{}, wrongTenant()
	}
	var out objectmodel.ObjectRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		scanned, scanErr := scanObject(r.QueryRow(ctx, sqlSelectObject, uuidArg(id), uuidArg(tenant)))
		if scanErr != nil {
			return notFound(scanErr, objectmodel.ErrObjectNotFound)
		}
		out = scanned
		return nil
	})
	if err != nil {
		return objectmodel.ObjectRecord{}, wrapStore(err)
	}
	return out, nil
}

// AppendObjectVersion appends one immutable version inside the caller's
// transaction, fenced on the object's current version number: the fence
// moves under its expected value, a concurrent append wins, and the loser
// sees ErrVersionStale. An idempotent re-present of the same number is the
// same stale answer — the service dedups before it calls. A missing object
// is ErrObjectNotFound.
func (s *Store) AppendObjectVersion(ctx context.Context, r persistence.Runner, version objectmodel.ObjectVersion, expectedCurrent int) (objectmodel.ObjectRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	if r == nil {
		return objectmodel.ObjectRecord{}, nilRunner()
	}
	if version.Tenant != sec.Tenant() {
		return objectmodel.ObjectRecord{}, wrongTenant()
	}
	if _, err := r.Exec(ctx, sqlInsertObjectVersion, versionArgs(version)...); err != nil {
		if isUniqueOn(err, constraintVersionKey) {
			return objectmodel.ObjectRecord{}, objectmodel.ErrVersionStale
		}
		return objectmodel.ObjectRecord{}, wrapStore(err)
	}
	updated, err := scanObject(r.QueryRow(ctx, sqlAppendObjectVersionFence,
		uuidArg(version.Object), uuidArg(sec.Tenant()), version.Version,
		version.CreatedAt, expectedCurrent))
	if err == nil {
		return updated, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return objectmodel.ObjectRecord{}, wrapStore(err)
	}
	// The fence lost. Load the record to separate the missing object from
	// the moved fence: both answers are refusals, but they are different
	// refusals. Which number the fence moved to is the service's next
	// question, not this one's.
	if _, loadErr := scanObject(r.QueryRow(ctx, sqlSelectObject,
		uuidArg(version.Object), uuidArg(sec.Tenant()))); loadErr != nil {
		if errors.Is(loadErr, pgx.ErrNoRows) {
			return objectmodel.ObjectRecord{}, objectmodel.ErrObjectNotFound
		}
		return objectmodel.ObjectRecord{}, wrapStore(loadErr)
	}
	return objectmodel.ObjectRecord{}, objectmodel.ErrVersionStale
}

// ObjectVersion loads one version row; absence is ErrVersionNotFound.
func (s *Store) ObjectVersion(ctx context.Context, tenant identity.TenantID, id objectmodel.ObjectID, number int) (objectmodel.ObjectVersion, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.ObjectVersion{}, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return objectmodel.ObjectVersion{}, err
	}
	if tenant != sec.Tenant() {
		return objectmodel.ObjectVersion{}, wrongTenant()
	}
	var out objectmodel.ObjectVersion
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		scanned, scanErr := scanVersion(r.QueryRow(ctx, sqlSelectObjectVersion,
			uuidArg(id), number, uuidArg(tenant)))
		if scanErr != nil {
			return notFound(scanErr, objectmodel.ErrVersionNotFound)
		}
		out = scanned
		return nil
	})
	if err != nil {
		return objectmodel.ObjectVersion{}, wrapStore(err)
	}
	return out, nil
}

// CurrentVersion loads the object's current version row through the
// record's own projection; absence is ErrVersionNotFound.
func (s *Store) CurrentVersion(ctx context.Context, tenant identity.TenantID, id objectmodel.ObjectID) (objectmodel.ObjectVersion, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.ObjectVersion{}, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return objectmodel.ObjectVersion{}, err
	}
	if tenant != sec.Tenant() {
		return objectmodel.ObjectVersion{}, wrongTenant()
	}
	var out objectmodel.ObjectVersion
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		scanned, scanErr := scanVersion(r.QueryRow(ctx, sqlSelectCurrentVersion,
			uuidArg(id), uuidArg(tenant)))
		if scanErr != nil {
			return notFound(scanErr, objectmodel.ErrVersionNotFound)
		}
		out = scanned
		return nil
	})
	if err != nil {
		return objectmodel.ObjectVersion{}, wrapStore(err)
	}
	return out, nil
}

// ListObjectSample returns one bounded sample of the tenant's objects
// across every kind, oldest-identifier first — the restore drill's
// sampling read. The table answers service actors only, and a foreign
// tenant's question sees the same nothing a missing row would show.
func (s *Store) ListObjectSample(ctx context.Context, tenant identity.TenantID, limit int) ([]objectmodel.ObjectRecord, error) {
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
	if limit <= 0 {
		return nil, nil
	}
	var out []objectmodel.ObjectRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlListObjectSample, uuidArg(tenant), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			scanned, scanErr := scanObject(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, scanned)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// ListObjectsByKind returns one kind's objects for the tenant, oldest
// first, keyset-paginated by the time-ordered object identifier; the
// exclusive cursor zero starts from the oldest. A non-positive limit is
// the empty page.
func (s *Store) ListObjectsByKind(ctx context.Context, tenant identity.TenantID, slug objectmodel.KindSlug, cursor objectmodel.ObjectID, limit int) ([]objectmodel.ObjectRecord, error) {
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
	if limit <= 0 {
		return nil, nil
	}
	var out []objectmodel.ObjectRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlListObjectsByKind,
			uuidArg(tenant), string(slug), uuidArg(cursor), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			scanned, scanErr := scanObject(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, scanned)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// SetObjectState records the object's lifecycle state, fenced on the
// expected current state: a concurrent transition wins and the loser sees
// ErrStateStale. The lifecycle engine calls this to project the state
// machine's verdicts.
func (s *Store) SetObjectState(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id objectmodel.ObjectID, from, to objectmodel.ObjectState, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return err
	}
	if r == nil {
		return nilRunner()
	}
	if tenant != sec.Tenant() {
		return wrongTenant()
	}
	affected, err := r.Exec(ctx, sqlSetObjectState,
		uuidArg(id), uuidArg(tenant), string(from), string(to), at)
	if err != nil {
		return wrapStore(err)
	}
	if affected == 0 {
		return objectmodel.ErrStateStale
	}
	return nil
}

// BindAttachment binds one object to one anchor with a role, inside the
// caller's transaction; a live duplicate is ErrAttachmentExists.
func (s *Store) BindAttachment(ctx context.Context, r persistence.Runner, rec objectmodel.Attachment) (objectmodel.Attachment, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.Attachment{}, err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return objectmodel.Attachment{}, err
	}
	if r == nil {
		return objectmodel.Attachment{}, nilRunner()
	}
	if rec.Tenant != sec.Tenant() {
		return objectmodel.Attachment{}, wrongTenant()
	}
	if _, err := r.Exec(ctx, sqlInsertAttachment, attachmentArgs(rec)...); err != nil {
		if isUniqueOn(err, constraintAttachmentLive) {
			return objectmodel.Attachment{}, objectmodel.ErrAttachmentExists
		}
		return objectmodel.Attachment{}, wrapStore(err)
	}
	return rec, nil
}

// DetachAttachment closes one live binding with a technical reason; the
// database's coupling CHECK refuses an empty reason, and a binding that is
// absent or already closed is ErrAttachmentNotFound.
func (s *Store) DetachAttachment(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id objectmodel.AttachmentID, reason string, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return err
	}
	if r == nil {
		return nilRunner()
	}
	if tenant != sec.Tenant() {
		return wrongTenant()
	}
	affected, err := r.Exec(ctx, sqlDetachAttachment,
		uuidArg(id), uuidArg(tenant), at, reason)
	if err != nil {
		return wrapStore(err)
	}
	if affected == 0 {
		return objectmodel.ErrAttachmentNotFound
	}
	return nil
}

// DetachAllForObject closes every live binding of one object and returns
// how many: the supersession path.
func (s *Store) DetachAllForObject(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id objectmodel.ObjectID, reason string, at time.Time) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return 0, err
	}
	if r == nil {
		return 0, nilRunner()
	}
	if tenant != sec.Tenant() {
		return 0, wrongTenant()
	}
	affected, err := r.Exec(ctx, sqlDetachAllForObject,
		uuidArg(id), uuidArg(tenant), at, reason)
	if err != nil {
		return 0, wrapStore(err)
	}
	return affected, nil
}

// AttachmentsByObject lists one object's bindings in the order they were
// made, the live ones ahead of the history.
func (s *Store) AttachmentsByObject(ctx context.Context, tenant identity.TenantID, id objectmodel.ObjectID) ([]objectmodel.Attachment, error) {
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
	var out []objectmodel.Attachment
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlSelectAttachmentsByObject, uuidArg(id), uuidArg(tenant))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			scanned, scanErr := scanAttachment(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, scanned)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// AttachmentsByAnchor lists one anchor's live bindings in the order they
// were made.
func (s *Store) AttachmentsByAnchor(ctx context.Context, tenant identity.TenantID, anchor objectmodel.AnchorKind, ref [16]byte) ([]objectmodel.Attachment, error) {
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
	var out []objectmodel.Attachment
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlSelectAttachmentsByAnchor,
			uuidArg(tenant), string(anchor), uuidArg(ref))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			scanned, scanErr := scanAttachment(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, scanned)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// InsertTransfer opens one transfer session row — the staging record of an
// in-flight upload or download, carrying the pre-minted object identifier
// the session will commit.
func (s *Store) InsertTransfer(ctx context.Context, r persistence.Runner, rec objectmodel.TransferRecord) (objectmodel.TransferRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.TransferRecord{}, err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return objectmodel.TransferRecord{}, err
	}
	if r == nil {
		return objectmodel.TransferRecord{}, nilRunner()
	}
	if rec.Tenant != sec.Tenant() {
		return objectmodel.TransferRecord{}, wrongTenant()
	}
	if _, err := r.Exec(ctx, sqlInsertTransfer, transferArgs(rec)...); err != nil {
		return objectmodel.TransferRecord{}, wrapStore(err)
	}
	return rec, nil
}

// Transfer loads one session; a foreign tenant's session is
// indistinguishable from a missing one (ErrTransferNotFound).
func (s *Store) Transfer(ctx context.Context, tenant identity.TenantID, id objectmodel.TransferID) (objectmodel.TransferRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.TransferRecord{}, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return objectmodel.TransferRecord{}, err
	}
	if tenant != sec.Tenant() {
		return objectmodel.TransferRecord{}, wrongTenant()
	}
	var out objectmodel.TransferRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		scanned, scanErr := scanTransfer(r.QueryRow(ctx, sqlSelectTransfer, uuidArg(id), uuidArg(tenant)))
		if scanErr != nil {
			return notFound(scanErr, objectmodel.ErrTransferNotFound)
		}
		out = scanned
		return nil
	})
	if err != nil {
		return objectmodel.TransferRecord{}, wrapStore(err)
	}
	return out, nil
}

// SetTransferState records the session's state, fenced on the expected
// current state: a committed session is immutable and a stale transition
// is ErrTransferState.
func (s *Store) SetTransferState(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id objectmodel.TransferID, from, to objectmodel.TransferState, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return err
	}
	if r == nil {
		return nilRunner()
	}
	if tenant != sec.Tenant() {
		return wrongTenant()
	}
	affected, err := r.Exec(ctx, sqlSetTransferState,
		uuidArg(id), uuidArg(tenant), string(from), string(to), at)
	if err != nil {
		return wrapStore(err)
	}
	if affected == 0 {
		return objectmodel.ErrTransferState
	}
	return nil
}

// ExpiredStagingTransfers returns the tenant's staging sessions past their
// expiry, oldest first: the reconciliation sweeper's candidates. A
// non-positive limit is the empty page.
func (s *Store) ExpiredStagingTransfers(ctx context.Context, tenant identity.TenantID, before time.Time, limit int) ([]objectmodel.TransferRecord, error) {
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
	if limit <= 0 {
		return nil, nil
	}
	var out []objectmodel.TransferRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlExpiredStagingTransfers,
			uuidArg(tenant), before, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			scanned, scanErr := scanTransfer(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, scanned)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// InsertIntegrityCheck appends one integrity-check row, inside the caller's
// transaction: the blob row is resolved by its dedup identity first, so a
// check against a blob that does not exist is ErrBlobNotFound and never a
// trail row with a dangling reference.
// sqlLockTenant takes the tenant's quota-serialization advisory lock for
// the caller's transaction: transaction-scoped, so it releases at commit or
// rollback without anyone remembering to free it, and keyed by the tenant so
// concurrent commits of one tenant count and insert under one order while
// other tenants proceed unhindered.
const sqlLockTenant = `
SELECT pg_advisory_xact_lock(hashtextextended($1, 0))
`

// LockTenant takes the tenant's quota-serialization lock for the caller's
// transaction.
func (s *Store) LockTenant(ctx context.Context, r persistence.Runner, tenant identity.TenantID) error {
	_, sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if sec.Tenant() != tenant {
		return faults.New(faults.CategoryAuthorization, codeWrongTenant, detailWrongTenant)
	}
	if _, err := r.Exec(ctx, sqlLockTenant, tenant.String()); err != nil {
		return wrapStore(err)
	}
	return nil
}

func (s *Store) InsertIntegrityCheck(ctx context.Context, r persistence.Runner, rec objectmodel.IntegrityCheck) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return err
	}
	if r == nil {
		return nilRunner()
	}
	if rec.Tenant != sec.Tenant() || rec.Blob.Tenant != rec.Tenant {
		return wrongTenant()
	}
	blob, err := scanBlob(r.QueryRow(ctx, sqlSelectBlob,
		uuidArg(rec.Blob.Tenant), string(rec.Blob.Algorithm), rec.Blob.Hash.String()))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return objectmodel.ErrBlobNotFound
		}
		return wrapStore(err)
	}
	if _, err := r.Exec(ctx, sqlInsertIntegrityCheck,
		uuidArg(rec.ID), uuidArg(rec.Tenant), uuidArg(blob.ID),
		rec.CheckType, rec.Outcome, uuidArg(rec.Checker),
		rec.CheckedAt, rec.Detail); err != nil {
		return wrapStore(err)
	}
	return nil
}

// scanKind scans one kind row.
func scanKind(row pgx.Row) (objectmodel.KindRecord, error) {
	var (
		id             pgtype.UUID
		kind           string
		metadata       []byte
		declared       []byte
		maxSize        *int64
		families       []byte
		multipartHint  *int64
		policyID       pgtype.UUID
		retentionClass string
		state          string
		createdBy      pgtype.UUID
		createdAt      time.Time
		updatedAt      time.Time
	)
	if err := row.Scan(&id, &kind, &metadata, &declared, &maxSize, &families,
		&multipartHint, &policyID, &retentionClass, &state, &createdBy,
		&createdAt, &updatedAt); err != nil {
		return objectmodel.KindRecord{}, err
	}
	out := objectmodel.KindRecord{
		ID:              objectmodel.KindID(id.Bytes),
		Kind:            objectmodel.KindSlug(kind),
		MetadataSchema:  metadata,
		DeclaredIndexes: declared,
		RetentionClass:  objectmodel.RetentionClass(retentionClass),
		State:           objectmodel.KindState(state),
		CreatedBy:       identity.PrincipalID(createdBy.Bytes),
		CreatedAt:       createdAt,
		UpdatedAt:       updatedAt,
	}
	if policyID.Valid {
		out.DefaultPolicyID = objectmodel.PolicyID(policyID.Bytes)
	}
	if maxSize != nil {
		out.MaxSizeBytes = *maxSize
	}
	if multipartHint != nil {
		out.MultipartHintBytes = *multipartHint
	}
	if len(families) > 0 {
		var parsed []objectmodel.MediaFamily
		if err := json.Unmarshal(families, &parsed); err != nil {
			return objectmodel.KindRecord{}, err
		}
		out.MediaFamilies = parsed
	}
	return out, nil
}

// scanBlob scans one blob row. A NULL hash cannot occur — the coupling
// CHECK forbids it — but a hash that does not parse is still refused rather
// than guessed.
func scanBlob(row pgx.Row) (objectmodel.BlobRecord, error) {
	var (
		id           pgtype.UUID
		tenant       pgtype.UUID
		algorithm    string
		hash         string
		size         int64
		providerKey  string
		keyVersion   int
		refcount     int
		state        string
		firstSeen    time.Time
		lastVerified time.Time
		updatedAt    time.Time
	)
	if err := row.Scan(&id, &tenant, &algorithm, &hash, &size, &providerKey,
		&keyVersion, &refcount, &state, &firstSeen, &lastVerified, &updatedAt); err != nil {
		return objectmodel.BlobRecord{}, err
	}
	parsed, err := objectmodel.ParseContentHash(hash)
	if err != nil {
		return objectmodel.BlobRecord{}, err
	}
	return objectmodel.BlobRecord{
		ID:           objectmodel.BlobID(id.Bytes),
		Tenant:       identity.TenantID(tenant.Bytes),
		Algorithm:    objectmodel.HashAlgorithm(algorithm),
		Hash:         parsed,
		Size:         size,
		ProviderKey:  providerKey,
		KeyVersion:   keyVersion,
		RefCount:     refcount,
		State:        objectmodel.BlobState(state),
		FirstSeenAt:  firstSeen,
		LastVerified: lastVerified,
		UpdatedAt:    updatedAt,
	}, nil
}

// scanObject scans one object record row.
func scanObject(row pgx.Row) (objectmodel.ObjectRecord, error) {
	var (
		id             pgtype.UUID
		tenant         pgtype.UUID
		kind           string
		owner          pgtype.UUID
		currentState   string
		currentVersion int
		createdAt      time.Time
		updatedAt      time.Time
	)
	if err := row.Scan(&id, &tenant, &kind, &owner, &currentState,
		&currentVersion, &createdAt, &updatedAt); err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	out := objectmodel.ObjectRecord{
		ID:             objectmodel.ObjectID(id.Bytes),
		Tenant:         identity.TenantID(tenant.Bytes),
		Kind:           objectmodel.KindSlug(kind),
		State:          objectmodel.ObjectState(currentState),
		CurrentVersion: currentVersion,
		CreatedAt:      createdAt,
		UpdatedAt:      updatedAt,
	}
	if owner.Valid {
		out.Owner = identity.PrincipalID(owner.Bytes)
	}
	return out, nil
}

// scanVersion scans one object version row. The blob reference rides the
// present-or-absent pair the coupling CHECK enforces, so an absent pair
// scans as the zero hash — the metadata-only shape.
func scanVersion(row pgx.Row) (objectmodel.ObjectVersion, error) {
	var (
		objectID    pgtype.UUID
		number      int
		tenant      pgtype.UUID
		blobAlgo    *string
		blobHash    *string
		sizeBytes   int64
		metadata    []byte
		reason      string
		corrects    *int
		actor       pgtype.UUID
		basis       string
		correlation string
		createdAt   time.Time
	)
	if err := row.Scan(&objectID, &number, &tenant, &blobAlgo, &blobHash,
		&sizeBytes, &metadata, &reason, &corrects, &actor, &basis,
		&correlation, &createdAt); err != nil {
		return objectmodel.ObjectVersion{}, err
	}
	out := objectmodel.ObjectVersion{
		Object:      objectmodel.ObjectID(objectID.Bytes),
		Version:     number,
		Tenant:      identity.TenantID(tenant.Bytes),
		Size:        sizeBytes,
		Metadata:    metadata,
		Reason:      objectmodel.VersionReason(reason),
		Actor:       identity.PrincipalID(actor.Bytes),
		Basis:       identity.ReasonCode(basis),
		Correlation: correlation,
		CreatedAt:   createdAt,
	}
	if blobHash != nil {
		parsed, err := objectmodel.ParseContentHash(*blobHash)
		if err != nil {
			return objectmodel.ObjectVersion{}, err
		}
		out.BlobHash = parsed
	}
	if corrects != nil {
		out.CorrectsVersion = *corrects
	}
	return out, nil
}

// scanAttachment scans one attachment row.
func scanAttachment(row pgx.Row) (objectmodel.Attachment, error) {
	var (
		id           pgtype.UUID
		tenant       pgtype.UUID
		anchorKind   string
		anchorRef    pgtype.UUID
		objectID     pgtype.UUID
		role         string
		visibility   string
		binder       pgtype.UUID
		boundAt      time.Time
		detachedAt   *time.Time
		detachReason string
	)
	if err := row.Scan(&id, &tenant, &anchorKind, &anchorRef, &objectID,
		&role, &visibility, &binder, &boundAt, &detachedAt, &detachReason); err != nil {
		return objectmodel.Attachment{}, err
	}
	out := objectmodel.Attachment{
		ID:           objectmodel.AttachmentID(id.Bytes),
		Tenant:       identity.TenantID(tenant.Bytes),
		AnchorKind:   objectmodel.AnchorKind(anchorKind),
		AnchorRef:    anchorRef.Bytes,
		Object:       objectmodel.ObjectID(objectID.Bytes),
		Role:         objectmodel.AttachmentRole(role),
		Visibility:   objectmodel.AttachmentVisibility(visibility),
		Binder:       identity.PrincipalID(binder.Bytes),
		BoundAt:      boundAt,
		DetachReason: detachReason,
	}
	if detachedAt != nil {
		out.DetachedAt = *detachedAt
		out.IsDetached = true
	}
	return out, nil
}

// scanTransfer scans one transfer session row.
func scanTransfer(row pgx.Row) (objectmodel.TransferRecord, error) {
	var (
		id             pgtype.UUID
		tenant         pgtype.UUID
		kind           string
		owner          pgtype.UUID
		objectID       pgtype.UUID
		direction      string
		declaredSize   int64
		declaredHash   *string
		providerUpload string
		state          string
		stagingExpires time.Time
		createdAt      time.Time
		updatedAt      time.Time
	)
	if err := row.Scan(&id, &tenant, &kind, &owner, &objectID, &direction,
		&declaredSize, &declaredHash, &providerUpload, &state, &stagingExpires,
		&createdAt, &updatedAt); err != nil {
		return objectmodel.TransferRecord{}, err
	}
	out := objectmodel.TransferRecord{
		ID:               objectmodel.TransferID(id.Bytes),
		Tenant:           identity.TenantID(tenant.Bytes),
		Kind:             objectmodel.KindSlug(kind),
		Object:           objectmodel.ObjectID(objectID.Bytes),
		Direction:        objectmodel.TransferDirection(direction),
		DeclaredSize:     declaredSize,
		ProviderUploadID: providerUpload,
		State:            objectmodel.TransferState(state),
		StagingExpiresAt: stagingExpires,
		CreatedAt:        createdAt,
		UpdatedAt:        updatedAt,
	}
	if owner.Valid {
		out.Owner = identity.PrincipalID(owner.Bytes)
	}
	if declaredHash != nil {
		parsed, err := objectmodel.ParseContentHash(*declaredHash)
		if err != nil {
			return objectmodel.TransferRecord{}, err
		}
		out.DeclaredHash = parsed
	}
	return out, nil
}

// versionArgs renders one version row's arguments in the insert's column
// order: the blob reference is the pair present-or-absent, the correction
// pointer rides NULL unless the reason is a correction, and the byte size
// rides the column's own default because the blob row owns the byte truth.
func versionArgs(version objectmodel.ObjectVersion) []any {
	var blobAlgorithm, blobHash, corrects any
	if !version.BlobHash.IsZero() {
		blobAlgorithm = string(objectmodel.AlgorithmSHA256)
		blobHash = version.BlobHash.String()
	}
	if version.CorrectsVersion != 0 {
		corrects = version.CorrectsVersion
	}
	return []any{
		uuidArg(version.Object), version.Version, uuidArg(version.Tenant),
		blobAlgorithm, blobHash, version.Size, jsonbDocument(version.Metadata), string(version.Reason),
		corrects, uuidArg(version.Actor), string(version.Basis),
		version.Correlation, version.CreatedAt,
	}
}

// jsonbDocument maps one version's metadata document onto the metadata
// column's NOT NULL jsonb: an absent document is the empty JSON object,
// because the version model's zero value carries no document while the
// column refuses SQL NULL — the model-to-schema mapping the store owns.
func jsonbDocument(document []byte) []byte {
	if len(document) == 0 {
		return []byte("{}")
	}
	return document
}

// attachmentArgs renders one attachment row's arguments.
func attachmentArgs(rec objectmodel.Attachment) []any {
	return []any{
		uuidArg(rec.ID), uuidArg(rec.Tenant), string(rec.AnchorKind),
		uuidArg(rec.AnchorRef), uuidArg(rec.Object), string(rec.Role),
		string(rec.Visibility), uuidArg(rec.Binder), rec.BoundAt,
	}
}

// transferArgs renders one transfer session row's arguments.
func transferArgs(rec objectmodel.TransferRecord) []any {
	var declaredHash any
	if !rec.DeclaredHash.IsZero() {
		declaredHash = rec.DeclaredHash.String()
	}
	return []any{
		uuidArg(rec.ID), uuidArg(rec.Tenant), string(rec.Kind),
		nullablePrincipal(rec.Owner), uuidArg(rec.Object),
		string(rec.Direction), rec.DeclaredSize, declaredHash,
		rec.ProviderUploadID, string(rec.State), rec.StagingExpiresAt,
		rec.CreatedAt, rec.UpdatedAt,
	}
}

// uuidArg converts a record identifier into the driver's uuid value.
func uuidArg(id [16]byte) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: true}
}

// nullablePrincipal converts a principal identifier into the driver's
// nullable uuid value: the zero principal is the system object's NULL
// owner, never a principal.
func nullablePrincipal(id identity.PrincipalID) any {
	if id.IsZero() {
		return nil
	}
	return uuidArg(id)
}

// nullablePolicy converts a policy reference into the driver's nullable
// uuid value.
func nullablePolicy(id objectmodel.PolicyID) any {
	if id.IsZero() {
		return nil
	}
	return uuidArg(id)
}

// nullableJSON converts a schema or index document into the driver's
// nullable bytea-shaped value: an absent document is NULL, not empty bytes.
func nullableJSON(document []byte) any {
	if len(document) == 0 {
		return nil
	}
	return document
}

// nullableFamilies converts the media-family constraint into the driver's
// nullable jsonb value: no declared families is NULL, and the shape is
// serialized from the typed vocabulary, never accepted as raw bytes.
func nullableFamilies(families []objectmodel.MediaFamily) any {
	if len(families) == 0 {
		return nil
	}
	encoded, err := json.Marshal(families)
	if err != nil {
		return nil
	}
	return encoded
}

// nullableSize converts a size ceiling into the driver's nullable bigint
// value: an undeclared ceiling is NULL, because the CHECK refuses a
// non-positive declared one.
func nullableSize(size int64) any {
	if size <= 0 {
		return nil
	}
	return size
}

// nilRunner builds the nil-Runner fault with its fixed detail: a write
// without the caller's transaction is a programming defect, never a nil
// interface panic.
func nilRunner() error {
	return faults.New(faults.CategoryValidation, codeNilRunner, detailNilRunner)
}

// wrongTenant builds the wrong-tenant fault with its fixed detail.
func wrongTenant() error {
	return faults.New(faults.CategoryAuthorization, codeWrongTenant, detailWrongTenant)
}

// objectMismatch builds the shape fault of the atomic object insert.
func objectMismatch() error {
	return faults.New(faults.CategoryValidation, codeObjectMismatch, detailObjectMismatch)
}

// isUniqueOn reports whether the error is PostgreSQL's unique-constraint
// violation for the named constraint anywhere in its chain, so the exists
// sentinels map exactly the constraint they mean.
func isUniqueOn(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == codePGUniqueViolation && pgErr.ConstraintName == constraint
}

// wrapStore passes the objectmodel sentinels, the caller's context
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
	if errors.Is(err, objectmodel.ErrKindNotFound) ||
		errors.Is(err, objectmodel.ErrKindExists) ||
		errors.Is(err, objectmodel.ErrBlobNotFound) ||
		errors.Is(err, objectmodel.ErrObjectNotFound) ||
		errors.Is(err, objectmodel.ErrVersionNotFound) ||
		errors.Is(err, objectmodel.ErrVersionStale) ||
		errors.Is(err, objectmodel.ErrStateStale) ||
		errors.Is(err, objectmodel.ErrTransferNotFound) ||
		errors.Is(err, objectmodel.ErrTransferState) ||
		errors.Is(err, objectmodel.ErrAttachmentExists) ||
		errors.Is(err, objectmodel.ErrAttachmentNotFound) {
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
