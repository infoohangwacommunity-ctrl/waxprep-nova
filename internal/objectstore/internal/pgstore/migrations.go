package pgstore

import (
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// The objectstore schema steps, one named declaration per step, versions 13
// through 16 in the global ascending scheme (jobs holds 1, 3 and 5; the
// scheduler 2, 4 and 12; identity 6 through 11 and 21). Every step creates
// its tables, builds their indexes and then installs their row-level
// security policies — in that order, inside the same script, so a policy
// never exists without its data path and the migrator's own statements run
// before FORCE ROW LEVEL SECURITY makes even the table owner subject to the
// policies. No step runs DML against another owner's tables: the day-one
// storage grants live in identity's own step (identity-v7), and the seed
// rows the later data lifecycle steps need ride those steps, not these.
//
// What is deliberately absent from every table: any column that could hold
// a descriptive fact about a student as a person, and any column that
// decides what a stored thing means. Meaning is versioned metadata
// validated against a registered kind's optional schema; the substrate
// itself stays blank. Kinds are data, never tables per domain.
//
// The policy shapes are the InitPlan form from the row-level security
// performance literature, the identity precedent: the current_setting call
// sits inside a sub-select so the planner evaluates it once per statement
// instead of once per row, and a missing setting renders NULL, which denies
// the row — a clean deny, never an error. The service policies require both
// the tenant match and the service actor kind, so even technical actors
// stay inside their walls; the owner policies add the principal-scoped
// SELECT surface on the two tables a subject may read their own rows from.
//
// Every CHECK constraint carries only the shipped vocabulary values: the
// reserved values (the deferred deletion stage's purge states, the legal
// hold state, the recompute version reason, the evidential retention
// class) exist in the Go vocabulary with reserved-marker doc comments and
// are refused by the database here, so no shipped code path can emit one
// and no unshipped stage can smuggle a synonym in through data.
const (
	// migrationObjectstoreV1 creates the kind registry and the blob table.
	// object_kinds is global by design — the blank check's mechanism: a kind
	// row is registered data that later stages add through the
	// authorization-gated interface, so the table carries no tenant column
	// and its wall is the actor-kind-only policy (the access_grants form),
	// with ENABLE and FORCE making the wall bind the owner too. object_blobs
	// is the tenant-walled content plane: one tenant's immutable copy of a
	// particular content address, its envelope key version, its reference
	// count and its verification trail, deduplicated per tenant by the
	// (tenant, algorithm, hash) identity so no tenant's bytes are ever
	// shared across the wall. The partial indexes serve the two sweeper
	// queries: the audit sample reads available blobs oldest-verified first,
	// and orphan classification reads the reference-count-zero rows.
	migrationObjectstoreV1 = `
CREATE TABLE object_kinds (
    id uuid PRIMARY KEY,
    kind text NOT NULL UNIQUE,
    metadata_schema jsonb NULL,
    declared_indexes jsonb NULL,
    max_size_bytes bigint NULL CHECK (max_size_bytes IS NULL OR max_size_bytes > 0),
    media_families jsonb NULL,
    multipart_threshold_bytes bigint NULL CHECK (multipart_threshold_bytes IS NULL OR multipart_threshold_bytes > 0),
    default_policy_id uuid NULL,
    retention_class text NOT NULL CHECK (retention_class IN ('transient','brief','standard','durable')),
    state text NOT NULL CHECK (state IN ('draft','active','deprecated')),
    created_by uuid NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);
CREATE POLICY object_kinds_service ON object_kinds FOR ALL TO PUBLIC USING (
    (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    (select current_setting('wax.actor_kind', true)) = 'service'
);
ALTER TABLE object_kinds ENABLE ROW LEVEL SECURITY;
ALTER TABLE object_kinds FORCE ROW LEVEL SECURITY;
CREATE TABLE object_blobs (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL,
    algorithm text NOT NULL CHECK (algorithm IN ('sha-256')),
    hash text NOT NULL,
    size bigint NOT NULL CHECK (size >= 0),
    provider_key text NOT NULL,
    key_version integer NOT NULL,
    refcount integer NOT NULL CHECK (refcount >= 0),
    state text NOT NULL CHECK (state IN ('available','quarantined','orphaned')),
    first_seen_at timestamptz NOT NULL,
    last_verified_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);
CREATE UNIQUE INDEX object_blobs_identity ON object_blobs (tenant_id, algorithm, hash);
CREATE INDEX object_blobs_verify ON object_blobs (tenant_id, last_verified_at) WHERE state = 'available';
CREATE INDEX object_blobs_unreferenced ON object_blobs (tenant_id, first_seen_at) WHERE refcount = 0;
CREATE POLICY object_blobs_service ON object_blobs FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
ALTER TABLE object_blobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE object_blobs FORCE ROW LEVEL SECURITY;
`

	// migrationObjectstoreV2 creates the object records and their immutable
	// version chains. object_records is the logical thing the rest of the
	// system sees — a kind, a tenant, an owner principal (NULL for system
	// objects, and the owner policy's NULL comparison denies system rows to
	// subjects by construction), the current lifecycle state as the
	// substrate's projection and the current version number as a projection
	// of the chain, never a separate truth. Its owner policy gives a
	// principal the SELECT surface on their own rows; writes stay
	// service-only. object_versions is the append-only chain: the (object,
	// number) primary key from the scheduler's revisions pattern, an
	// optional blob reference (both algorithm and hash present or both
	// absent, the metadata-only shape), the versioned metadata document, the
	// reason it exists and its provenance. The correction coupling is a
	// database rule: a correction names a strictly earlier version and
	// nothing else does, so the chain cannot lie about what it fixes.
	migrationObjectstoreV2 = `
CREATE TABLE object_records (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL,
    kind text NOT NULL REFERENCES object_kinds (kind),
    owner_principal uuid NULL,
    current_state text NOT NULL CHECK (current_state IN ('active','dormant','archived','quarantined','detached')),
    current_version integer NOT NULL CHECK (current_version >= 1),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);
CREATE INDEX object_records_tenant_owner ON object_records (tenant_id, owner_principal);
CREATE INDEX object_records_tenant_kind ON object_records (tenant_id, kind);
CREATE POLICY object_records_service ON object_records FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
CREATE POLICY object_records_owner ON object_records FOR SELECT TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND owner_principal = (select NULLIF(current_setting('wax.principal_id', true), '')::uuid)
);
ALTER TABLE object_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE object_records FORCE ROW LEVEL SECURITY;
CREATE TABLE object_versions (
    object_id uuid NOT NULL REFERENCES object_records (id),
    version_number integer NOT NULL CHECK (version_number >= 1),
    tenant_id uuid NOT NULL,
    blob_algorithm text NULL CHECK (blob_algorithm IS NULL OR blob_algorithm IN ('sha-256')),
    blob_hash text NULL,
    size_bytes bigint NOT NULL CHECK (size_bytes >= 0) DEFAULT 0,
    metadata jsonb NOT NULL,
    reason text NOT NULL CHECK (reason IN ('initial','revision','correction','import')),
    corrects_version integer NULL,
    actor uuid NOT NULL,
    basis text NOT NULL CHECK (basis IN ('owner-rule','service-grant','membership-relation')),
    correlation text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL,
    PRIMARY KEY (object_id, version_number),
    CHECK ((blob_algorithm IS NULL AND blob_hash IS NULL) OR (blob_algorithm IS NOT NULL AND blob_hash IS NOT NULL)),
    CHECK ((reason = 'correction' AND corrects_version IS NOT NULL AND corrects_version < version_number) OR (reason <> 'correction' AND corrects_version IS NULL))
);
CREATE INDEX object_versions_tenant ON object_versions (tenant_id);
CREATE INDEX object_versions_blob ON object_versions (tenant_id, blob_hash) WHERE blob_hash IS NOT NULL;
CREATE POLICY object_versions_service ON object_versions FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
ALTER TABLE object_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE object_versions FORCE ROW LEVEL SECURITY;
`

	// migrationObjectstoreV3 creates the attachment bindings and the
	// transfer sessions. object_attachments is the polymorphic ownership
	// glue: an (anchor kind, anchor ref) pair plus an object, with no
	// foreign key to any other owner's table by design — each later stage
	// registers anchor vocabulary values as data, and the migrations gate
	// would fail a foreign reference anyway. One live binding may exist per
	// (anchor, object) pair — the partial unique index over the undetached
	// rows — and detaching closes the binding while keeping the history,
	// with the coupling CHECK making an undetached row without a reason and
	// a detached row with an empty reason both unrepresentable. The owner
	// policy gives a principal the SELECT surface on their own principal
	// anchor's live and historical bindings; the system anchor stays
	// service-only. object_transfers is the staging record of an in-flight
	// upload or download: the pre-minted object identifier the session will
	// commit (deliberately without a foreign key — during staging the object
	// does not exist yet), the provider multipart handle once opened, and
	// the bounded staging expiry the reconciliation sweeper honors. This
	// table is the resumability seam: a resumable upload is a longer-lived
	// staging session.
	migrationObjectstoreV3 = `
CREATE TABLE object_attachments (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL,
    anchor_kind text NOT NULL CHECK (anchor_kind IN ('principal','system')),
    anchor_ref uuid NOT NULL,
    object_id uuid NOT NULL REFERENCES object_records (id),
    role text NOT NULL CHECK (role <> ''),
    visibility text NOT NULL CHECK (visibility IN ('private')),
    binder uuid NOT NULL,
    bound_at timestamptz NOT NULL,
    detached_at timestamptz NULL,
    detach_reason text NOT NULL DEFAULT '',
    CHECK ((detached_at IS NULL AND detach_reason = '') OR (detached_at IS NOT NULL AND detach_reason <> ''))
);
CREATE UNIQUE INDEX object_attachments_live ON object_attachments (anchor_kind, anchor_ref, object_id) WHERE detached_at IS NULL;
CREATE INDEX object_attachments_anchor ON object_attachments (anchor_kind, anchor_ref) WHERE detached_at IS NULL;
CREATE INDEX object_attachments_object ON object_attachments (object_id) WHERE detached_at IS NULL;
CREATE INDEX object_attachments_tenant ON object_attachments (tenant_id);
CREATE POLICY object_attachments_service ON object_attachments FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
CREATE POLICY object_attachments_owner ON object_attachments FOR SELECT TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND anchor_kind = 'principal'
    AND anchor_ref = (select NULLIF(current_setting('wax.principal_id', true), '')::uuid)
);
ALTER TABLE object_attachments ENABLE ROW LEVEL SECURITY;
ALTER TABLE object_attachments FORCE ROW LEVEL SECURITY;
CREATE TABLE object_transfers (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL,
    kind text NOT NULL REFERENCES object_kinds (kind),
    owner_principal uuid NULL,
    object_id uuid NOT NULL,
    direction text NOT NULL CHECK (direction IN ('upload','download')),
    declared_size bigint NOT NULL CHECK (declared_size >= 0),
    declared_hash text NULL,
    provider_upload_id text NOT NULL DEFAULT '',
    state text NOT NULL CHECK (state IN ('staging','committed','abandoned','failed')),
    staging_expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);
CREATE INDEX object_transfers_staging ON object_transfers (staging_expires_at) WHERE state = 'staging';
CREATE INDEX object_transfers_tenant ON object_transfers (tenant_id);
CREATE POLICY object_transfers_service ON object_transfers FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
ALTER TABLE object_transfers ENABLE ROW LEVEL SECURITY;
ALTER TABLE object_transfers FORCE ROW LEVEL SECURITY;
`

	// migrationObjectstoreV4 creates the integrity-check trail: one row per
	// verification pass — ingest, read, audit or repair — over one blob,
	// with its outcome and its checker. Every verified read appends a row
	// (reads are integrity checks that pay rent), so the trail accumulates
	// for free as traffic flows and the audit sampler's findings are
	// already recorded. The table is tenant-walled and service-written; its
	// readers are the platform's own.
	migrationObjectstoreV4 = `
CREATE TABLE object_integrity_checks (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL,
    blob_id uuid NOT NULL REFERENCES object_blobs (id),
    check_type text NOT NULL CHECK (check_type IN ('ingest','read','audit','repair')),
    outcome text NOT NULL CHECK (outcome IN ('passed','failed')),
    checker uuid NOT NULL,
    checked_at timestamptz NOT NULL,
    detail text NOT NULL DEFAULT ''
);
CREATE INDEX object_integrity_checks_blob ON object_integrity_checks (blob_id, checked_at);
CREATE INDEX object_integrity_checks_tenant ON object_integrity_checks (tenant_id, checked_at);
CREATE POLICY object_integrity_checks_service ON object_integrity_checks FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
ALTER TABLE object_integrity_checks ENABLE ROW LEVEL SECURITY;
ALTER TABLE object_integrity_checks FORCE ROW LEVEL SECURITY;
`
)

// ownerObjectstore is the migration owner identity: the package tree whose
// gate entry owns these tables.
const ownerObjectstore = "internal/objectstore"

// The schema steps as migration declarations, versions 13 through 16.
var (
	migrationObjectstoreStepV1 = persistence.Migration{
		Version:       13,
		Name:          "objectstore-v1-kinds-blobs",
		Owner:         ownerObjectstore,
		SQL:           migrationObjectstoreV1,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationObjectstoreStepV2 = persistence.Migration{
		Version:       14,
		Name:          "objectstore-v2-objects-versions",
		Owner:         ownerObjectstore,
		SQL:           migrationObjectstoreV2,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationObjectstoreStepV3 = persistence.Migration{
		Version:       15,
		Name:          "objectstore-v3-attachments-transfers",
		Owner:         ownerObjectstore,
		SQL:           migrationObjectstoreV3,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationObjectstoreStepV4 = persistence.Migration{
		Version:       16,
		Name:          "objectstore-v4-integrity",
		Owner:         ownerObjectstore,
		SQL:           migrationObjectstoreV4,
		Compatibility: persistence.CompatibilityCompatible,
	}
)

// Migrations returns the objectstore schema steps, ordered by version. The
// composition root merges them into the one approved list, so the registry
// gate and the migration runner can never disagree about what the database
// should look like.
func Migrations() []persistence.Migration {
	return []persistence.Migration{
		migrationObjectstoreStepV1,
		migrationObjectstoreStepV2,
		migrationObjectstoreStepV3,
		migrationObjectstoreStepV4,
	}
}
