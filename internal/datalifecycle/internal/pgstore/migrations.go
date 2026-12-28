package pgstore

import (
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// The datalifecycle schema steps, one named declaration per step, versions
// 17 through 20 in the global ascending scheme (jobs holds 1, 3 and 5; the
// scheduler 2, 4 and 12; identity 6 through 11 and 21; the objectstore 13
// through 16). Every step creates its tables, builds their indexes, seeds
// the rows it needs and then installs its row-level security policies — in
// that order, inside the same script, so a policy never exists without its
// data path and no seed ever needs a stamp: seeds run before ENABLE and
// FORCE ROW LEVEL SECURITY, the identity precedent, and the walls bind the
// owner from the moment they exist. No step runs DML against another
// owner's tables: the objectstore's state vocabulary is shared by value in
// CHECK constraints, never by foreign reference, and the day-one
// lifecycle-manage grant lives in identity's own step.
//
// The wall shapes are the InitPlan form from the row-level security
// performance literature, the identity and objectstore precedent: the
// current_setting call sits inside a sub-select so the planner evaluates it
// once per statement instead of once per row, and a missing setting renders
// NULL, which denies the row — a clean deny, never an error. The two
// global system tables — the policy registry and the recovery registry —
// carry the actor-kind-only policy (the object_kinds form), because service
// data is never tenant-scoped; the three student tables — the transition
// history, the event log and the lineage edges — carry the tenant plus
// service-actor policy (the object_blobs form), because their rows are
// tenant-walled facts about student-related objects, born under ENABLE and
// FORCE with no subject-facing read surface at all.
//
// Every CHECK constraint carries only the shipped vocabulary values: the
// reserved event types of the deferred deletion stage, the legal-hold
// decision and Stage 11's recompute signal exist in the Go vocabulary with
// reserved-marker doc comments and are refused by the database here, so no
// shipped code path can emit one and no unshipped stage can smuggle a
// synonym in through data. The store test proves the refusal directly.
const (
	// migrationLifecycleV1 creates the policy registry and seeds the
	// system-default policy. lifecycle_policies is a global system table —
	// governance about governance, versioned like everything else: one row
	// per (policy, version), the scope the version applies to, the
	// additive-only serialized document, the effective window and the
	// governance stamps. The scope coupling is a database rule: the system
	// shape carries no tenant and no value, the tenant shape carries its
	// tenant, and the kind, anchor-role and object shapes carry their value
	// — the resolution ladder's data shape. The seed row is the
	// system-default policy the engine falls back to when no narrower shape
	// resolves, with the fixed identifier the Stage 08 direction assigned
	// and the fixed seed actor as its creator — a technical identifier that
	// names the migration itself, the same fixed-ID discipline the identity
	// day-one grants use. Its window opens at the storage direction's date
	// and never closes.
	migrationLifecycleV1 = `
CREATE TABLE lifecycle_policies (
    id uuid NOT NULL,
    version integer NOT NULL CHECK (version >= 1),
    applies_shape text NOT NULL CHECK (applies_shape IN ('system','tenant','kind','anchor-role','object')),
    applies_tenant uuid NULL,
    applies_value text NOT NULL DEFAULT '',
    document jsonb NOT NULL,
    effective_from timestamptz NOT NULL,
    effective_to timestamptz NULL,
    state text NOT NULL CHECK (state IN ('draft','active','deprecated')),
    created_by uuid NOT NULL,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (id, version),
    CHECK (effective_to IS NULL OR effective_to > effective_from),
    CHECK (
        (applies_shape = 'system' AND applies_tenant IS NULL AND applies_value = '')
        OR (applies_shape = 'tenant' AND applies_tenant IS NOT NULL AND applies_value = '')
        OR (applies_shape IN ('kind','anchor-role','object') AND applies_tenant IS NULL AND applies_value <> '')
    )
);
CREATE INDEX lifecycle_policies_active ON lifecycle_policies (id, version) WHERE state = 'active';
INSERT INTO lifecycle_policies (
    id, version, applies_shape, applies_tenant, applies_value, document,
    effective_from, effective_to, state, created_by, created_at)
    VALUES (
    '0193d2c6-0000-7000-8000-000000000007', 1, 'system', NULL, '',
    '{"v":1,"policy":"system-default","states":{"on_commit":"active"},"transitions":[],"retention":{"class":"standard","floor_days":90},"verify_reads":"full"}',
    '2026-12-24T00:00:00Z', NULL, 'active',
    '0193d2c6-0000-7000-8000-00000000ffff', '2026-12-24T00:00:00Z');
CREATE POLICY lifecycle_policies_service ON lifecycle_policies FOR ALL TO PUBLIC USING (
    (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    (select current_setting('wax.actor_kind', true)) = 'service'
);
ALTER TABLE lifecycle_policies ENABLE ROW LEVEL SECURITY;
ALTER TABLE lifecycle_policies FORCE ROW LEVEL SECURITY;
`

	// migrationLifecycleV2 creates the transition history and the event
	// log. lifecycle_records is the append-only state history: one row per
	// state entry, so a new state is a new row and history is never edited.
	// No transition exists without a trigger record, and the trigger
	// coupling is a database rule: a policy trigger names its rule and the
	// policy version that fired, and nothing else does. The state CHECK
	// carries exactly the five shipped object states — the reserved
	// deletion-stage states cannot arrive through data. The due partial
	// index serves the sweeper's claim: candidates in the active or dormant
	// states, oldest entry first, the migration-5 lesson applied on day
	// one. lifecycle_events is the append-only, per-object-ordered fact log
	// — the transactional outbox without the broker (decision D10): the
	// per-object sequence is the scheduler-revisions trick applied to
	// events, the UNIQUE (object, sequence) pair is the sequence's fence,
	// and the object column is NULL for tenant-level audit facts
	// (policy activations, quota refusals), which the unique pair does not
	// bind because NULL object identifiers are distinct. The type CHECK
	// carries ONLY the seventeen shipped event types; the eight reserved
	// types are Go vocabulary only, refused here so no shipped code path
	// can emit one. The indexes serve the three reads: the object replay
	// (tenant, object, sequence), the tenant's time-ordered log, and the
	// per-type consumption poll (tenant, type, event identifier — the
	// time-ordered identifiers are the time order).
	migrationLifecycleV2 = `
CREATE TABLE lifecycle_records (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL,
    object_id uuid NOT NULL,
    state text NOT NULL CHECK (state IN ('active','dormant','archived','quarantined','detached')),
    entered_at timestamptz NOT NULL,
    trigger_kind text NOT NULL CHECK (trigger_kind IN ('policy','operator','integrity')),
    trigger_ref text NOT NULL,
    trigger_rule text NOT NULL DEFAULT '',
    policy_id uuid NULL,
    policy_version integer NOT NULL DEFAULT 0,
    CHECK (
        (trigger_kind = 'policy' AND trigger_rule <> '' AND policy_id IS NOT NULL AND policy_version >= 1)
        OR (trigger_kind <> 'policy' AND trigger_rule = '' AND policy_id IS NULL AND policy_version = 0)
    )
);
CREATE INDEX lifecycle_records_object ON lifecycle_records (tenant_id, object_id, entered_at);
CREATE INDEX lifecycle_records_due ON lifecycle_records (tenant_id, entered_at) WHERE state IN ('active','dormant');
CREATE POLICY lifecycle_records_service ON lifecycle_records FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
ALTER TABLE lifecycle_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE lifecycle_records FORCE ROW LEVEL SECURITY;
CREATE TABLE lifecycle_events (
    event_id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL,
    object_id uuid NULL,
    seq integer NOT NULL CHECK (seq >= 1),
    type text NOT NULL CHECK (type IN (
        'object.committed','object.version.added','object.state.changed',
        'object.expired','object.archived','object.restored','object.quarantined',
        'object.repaired','attachment.bound','attachment.unbound','lineage.recorded',
        'derivation.invalidated','integrity.verified','integrity.failed',
        'policy.activated','object.presign.issued','quota.exceeded')),
    payload_version integer NOT NULL,
    payload jsonb NOT NULL,
    occurred_at timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL,
    correlation text NOT NULL DEFAULT '',
    UNIQUE (object_id, seq)
);
CREATE INDEX lifecycle_events_object ON lifecycle_events (tenant_id, object_id, seq);
CREATE INDEX lifecycle_events_tenant_time ON lifecycle_events (tenant_id, recorded_at);
CREATE INDEX lifecycle_events_type_time ON lifecycle_events (tenant_id, type, event_id);
CREATE POLICY lifecycle_events_service ON lifecycle_events FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
ALTER TABLE lifecycle_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE lifecycle_events FORCE ROW LEVEL SECURITY;
`

	// migrationLifecycleV3 creates the lineage edges: the recorded
	// parentage of derived artifacts, the graph the deletion stage's
	// propagation walker will one day walk and the invalidation fan-out
	// walks today. Recording is the producer's duty at write time, in the
	// same transaction as the derived object's commit; the edge binds its
	// input by mode — pinned to one version, or following the latest truth
	// — and the binding coupling is a database rule: a pinned edge names
	// its input version, a latest edge forbids one. The transform kind is
	// shape-checked only (never empty): its meaning belongs to the stage
	// that registered it. Supersession closes an edge by setting its
	// valid_to; the history stays, and the partial index over the live
	// edges serves the invalidation walk — the queries that must stay cheap
	// when a correction fans out.
	migrationLifecycleV3 = `
CREATE TABLE lineage_edges (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL,
    derived_object_id uuid NOT NULL,
    derived_version integer NOT NULL DEFAULT 0,
    input_object_id uuid NOT NULL,
    input_version integer NOT NULL DEFAULT 0,
    binding_mode text NOT NULL CHECK (binding_mode IN ('pinned','latest')),
    transform_kind text NOT NULL CHECK (transform_kind <> ''),
    transform_run text NOT NULL,
    valid_from timestamptz NOT NULL,
    valid_to timestamptz NULL,
    CHECK ((binding_mode = 'pinned' AND input_version >= 1) OR (binding_mode = 'latest' AND input_version = 0)),
    CHECK (valid_to IS NULL OR valid_to >= valid_from)
);
CREATE INDEX lineage_edges_live_input ON lineage_edges (input_object_id) WHERE valid_to IS NULL;
CREATE INDEX lineage_edges_derived ON lineage_edges (tenant_id, derived_object_id);
CREATE POLICY lineage_edges_service ON lineage_edges FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
ALTER TABLE lineage_edges ENABLE ROW LEVEL SECURITY;
ALTER TABLE lineage_edges FORCE ROW LEVEL SECURITY;
`

	// migrationLifecycleV4 creates the recovery registry: one record per
	// backup, restore or drill run, its manifest evidence document, its
	// start, and — once the run ends — its finish, outcome and evidence
	// reference. The outcome coupling is a database rule: a running record
	// has no finish and no evidence, a terminal one carries both — the
	// drill record the Stage 06 rule requires, because a backup that has
	// never been restored is only a hope. The table is a global system
	// table with the actor-kind-only wall: recovery evidence is service
	// data, never tenant-scoped.
	migrationLifecycleV4 = `
CREATE TABLE recovery_records (
    id uuid PRIMARY KEY,
    manifest_kind text NOT NULL CHECK (manifest_kind IN ('backup','restore','drill')),
    manifest jsonb NOT NULL,
    started_at timestamptz NOT NULL,
    finished_at timestamptz NULL,
    outcome text NOT NULL CHECK (outcome IN ('running','succeeded','failed')),
    evidence_ref text NOT NULL DEFAULT '',
    CHECK (
        (outcome = 'running' AND finished_at IS NULL AND evidence_ref = '')
        OR (outcome <> 'running' AND finished_at IS NOT NULL AND evidence_ref <> '')
    )
);
CREATE INDEX recovery_records_started ON recovery_records (started_at);
CREATE POLICY recovery_records_service ON recovery_records FOR ALL TO PUBLIC USING (
    (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    (select current_setting('wax.actor_kind', true)) = 'service'
);
ALTER TABLE recovery_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE recovery_records FORCE ROW LEVEL SECURITY;
`
)

// ownerLifecycle is the migration owner identity: the package tree whose
// gate entry owns these tables.
const ownerLifecycle = "internal/datalifecycle"

// The schema steps as migration declarations, versions 17 through 20.
var (
	migrationLifecycleStepV1 = persistence.Migration{
		Version:       17,
		Name:          "datalifecycle-v1-policies",
		Owner:         ownerLifecycle,
		SQL:           migrationLifecycleV1,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationLifecycleStepV2 = persistence.Migration{
		Version:       18,
		Name:          "datalifecycle-v2-records-events",
		Owner:         ownerLifecycle,
		SQL:           migrationLifecycleV2,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationLifecycleStepV3 = persistence.Migration{
		Version:       19,
		Name:          "datalifecycle-v3-lineage",
		Owner:         ownerLifecycle,
		SQL:           migrationLifecycleV3,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationLifecycleStepV4 = persistence.Migration{
		Version:       20,
		Name:          "datalifecycle-v4-recovery",
		Owner:         ownerLifecycle,
		SQL:           migrationLifecycleV4,
		Compatibility: persistence.CompatibilityCompatible,
	}
)

// Migrations returns the datalifecycle schema steps, ordered by version.
// The composition root merges them into the one approved list, so the
// registry gate and the migration runner can never disagree about what the
// database should look like.
func Migrations() []persistence.Migration {
	return []persistence.Migration{
		migrationLifecycleStepV1,
		migrationLifecycleStepV2,
		migrationLifecycleStepV3,
		migrationLifecycleStepV4,
	}
}
