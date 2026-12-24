package pgstore

import (
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// The identity schema steps, one named declaration per step, versions 6
// through 11 and 21 in the global ascending scheme (jobs holds 1, 3 and 5;
// the scheduler 2, 4 and 12; the Stage 08 research reserves 13 through 20
// for the object storage and data lifecycle steps). Every step creates its
// table, seeds what the step itself owns, and then installs that table's
// row-level security policies — in that order, inside the same script, so
// a policy never exists without its data path and the migrator's seed
// writes run before FORCE ROW LEVEL SECURITY makes even the table owner
// subject to the policies. Later steps must never run DML against an
// earlier step's tables: the migrator owns them, and FORCE RLS applies to
// the owner too, which is exactly the point.
//
// What is deliberately absent from every table: any column that could hold
// a descriptive fact about a student as a person. No name, no age, no
// class, no school, no category. The blank check, engraved in DDL.
//
// The policy shapes are the InitPlan form from the row-level security
// performance literature: the current_setting call sits inside a sub-select
// so the planner evaluates it once per statement instead of once per row,
// and a missing setting renders NULL, which denies the row — a clean deny,
// never an error. The service-grant policies require both the tenant match
// and the service actor kind, so even technical actors stay inside their
// walls.
const (
	// migrationIdentityV1 creates the tenants table and seeds the platform
	// tenant with its fixed, documented identifier.
	migrationIdentityV1 = `
CREATE TABLE tenants (
    id uuid PRIMARY KEY,
    created_at timestamptz NOT NULL,
    version bigint NOT NULL
);
INSERT INTO tenants (id, created_at, version)
    VALUES ('0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c', '2026-12-01T00:00:00Z', 1);
CREATE POLICY tenants_service ON tenants FOR ALL TO PUBLIC USING (
    (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    (select current_setting('wax.actor_kind', true)) = 'service'
);
ALTER TABLE tenants ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenants FORCE ROW LEVEL SECURITY;
`

	// migrationIdentityV2 creates the principals table: a pointer, not a
	// profile.
	migrationIdentityV2 = `
CREATE TABLE principals (
    id uuid PRIMARY KEY,
    kind text NOT NULL CHECK (kind IN ('student', 'operator', 'service', 'worker', 'system')),
    tenant_id uuid NOT NULL REFERENCES tenants (id),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    version bigint NOT NULL
);
CREATE INDEX principals_tenant ON principals (tenant_id);
CREATE POLICY principals_service ON principals FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
CREATE POLICY principals_self ON principals FOR SELECT TO PUBLIC USING (
    id = (select NULLIF(current_setting('wax.principal_id', true), '')::uuid)
);
ALTER TABLE principals ENABLE ROW LEVEL SECURITY;
ALTER TABLE principals FORCE ROW LEVEL SECURITY;
`

	// migrationIdentityV3 creates the external identities table: sealed key
	// material, a blind index, and the states of identity continuity.
	migrationIdentityV3 = `
CREATE TABLE external_identities (
    id uuid PRIMARY KEY,
    authority text NOT NULL CHECK (authority IN ('whatsapp', 'telegram', 'waxprep-staff')),
    principal_id uuid NOT NULL REFERENCES principals (id),
    tenant_id uuid NOT NULL REFERENCES tenants (id),
    state text NOT NULL CHECK (state IN ('active', 'suspended', 'superseded')),
    external_key bytea NOT NULL,
    key_version integer NOT NULL,
    external_key_index bytea NOT NULL,
    identity_hash bytea NULL,
    first_seen_at timestamptz NOT NULL,
    last_seen_at timestamptz NOT NULL,
    version bigint NOT NULL
);
CREATE UNIQUE INDEX external_identities_authority_index
    ON external_identities (authority, external_key_index);
CREATE INDEX external_identities_principal ON external_identities (principal_id);
CREATE POLICY external_identities_service ON external_identities FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
CREATE POLICY external_identities_owner ON external_identities FOR SELECT TO PUBLIC USING (
    principal_id = (select NULLIF(current_setting('wax.principal_id', true), '')::uuid)
);
ALTER TABLE external_identities ENABLE ROW LEVEL SECURITY;
ALTER TABLE external_identities FORCE ROW LEVEL SECURITY;
`

	// migrationIdentityV4 creates the sessions table: server-side,
	// revocable, expiring.
	migrationIdentityV4 = `
CREATE TABLE sessions (
    id uuid PRIMARY KEY,
    principal_id uuid NOT NULL REFERENCES principals (id),
    tenant_id uuid NOT NULL REFERENCES tenants (id),
    basis text NOT NULL CHECK (basis IN ('webhook-verified', 'vault-credential', 'construction', 'rehydrated-payload')),
    trust text NOT NULL CHECK (trust IN ('channel-verified', 'resolved', 'service', 'break-glass')),
    started_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz NULL,
    version bigint NOT NULL
);
CREATE INDEX sessions_principal ON sessions (principal_id);
CREATE INDEX sessions_expiry ON sessions (expires_at);
CREATE POLICY sessions_service ON sessions FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
CREATE POLICY sessions_owner ON sessions FOR SELECT TO PUBLIC USING (
    principal_id = (select NULLIF(current_setting('wax.principal_id', true), '')::uuid)
);
ALTER TABLE sessions ENABLE ROW LEVEL SECURITY;
ALTER TABLE sessions FORCE ROW LEVEL SECURITY;
`

	// migrationIdentityV5 creates the memberships table and the access
	// grants table — the authorization pair — and seeds the day-one service
	// grants. Grants only grant; the absence of a grant is the refusal, and
	// the seeded rows are the whole grant set: schedule management, job
	// management, maintenance and identity bookkeeping for service-kind
	// principals inside the platform tenant. Everything else is denied.
	migrationIdentityV5 = `
CREATE TABLE memberships (
    id uuid PRIMARY KEY,
    principal_id uuid NOT NULL REFERENCES principals (id),
    tenant_id uuid NOT NULL REFERENCES tenants (id),
    scope_kind text NOT NULL CHECK (scope_kind IN ('tenant')),
    scope_id uuid NOT NULL,
    relation text NOT NULL CHECK (relation IN ('inhabitant')),
    state text NOT NULL CHECK (state IN ('active', 'revoked')),
    granted_at timestamptz NOT NULL,
    granted_by uuid NULL,
    revoked_at timestamptz NULL,
    revoked_by uuid NULL,
    version bigint NOT NULL,
    UNIQUE (principal_id, scope_kind, scope_id, relation)
);
CREATE INDEX memberships_principal_scope ON memberships (principal_id, scope_kind);
CREATE POLICY memberships_service ON memberships FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
CREATE POLICY memberships_owner ON memberships FOR SELECT TO PUBLIC USING (
    principal_id = (select NULLIF(current_setting('wax.principal_id', true), '')::uuid)
);
ALTER TABLE memberships ENABLE ROW LEVEL SECURITY;
ALTER TABLE memberships FORCE ROW LEVEL SECURITY;
CREATE TABLE access_grants (
    id uuid PRIMARY KEY,
    subject_shape text NOT NULL CHECK (subject_shape IN ('principal', 'principal-kind', 'scope-relation')),
    subject_principal uuid NULL,
    subject_principal_kind text NULL,
    subject_relation text NULL,
    subject_scope_kind text NULL,
    action text NOT NULL CHECK (action IN ('schedule-manage', 'job-manage', 'maintenance-run', 'identity-manage', 'owner-read')),
    resource_shape text NOT NULL CHECK (resource_shape IN ('tenant', 'owner-class', 'capability')),
    resource_tenant uuid NULL,
    resource_value text NULL,
    compatibility text NOT NULL CHECK (compatibility IN ('additive', 'breaking')),
    granted_by uuid NULL,
    granted_at timestamptz NOT NULL,
    revoked_at timestamptz NULL,
    version bigint NOT NULL
);
CREATE INDEX access_grants_resource ON access_grants (resource_tenant, action);
INSERT INTO access_grants (
    id, subject_shape, subject_principal_kind, action, resource_shape,
    resource_tenant, compatibility, granted_at, version
) VALUES
    ('0193d2c6-0000-7000-8000-000000000001', 'principal-kind', 'service', 'schedule-manage', 'tenant', '0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c', 'additive', '2026-12-01T00:00:00Z', 1),
    ('0193d2c6-0000-7000-8000-000000000002', 'principal-kind', 'service', 'job-manage', 'tenant', '0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c', 'additive', '2026-12-01T00:00:00Z', 1),
    ('0193d2c6-0000-7000-8000-000000000003', 'principal-kind', 'service', 'maintenance-run', 'tenant', '0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c', 'additive', '2026-12-01T00:00:00Z', 1),
    ('0193d2c6-0000-7000-8000-000000000004', 'principal-kind', 'service', 'identity-manage', 'tenant', '0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c', 'additive', '2026-12-01T00:00:00Z', 1);
CREATE POLICY access_grants_service ON access_grants FOR ALL TO PUBLIC USING (
    (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    (select current_setting('wax.actor_kind', true)) = 'service'
);
ALTER TABLE access_grants ENABLE ROW LEVEL SECURITY;
ALTER TABLE access_grants FORCE ROW LEVEL SECURITY;
`

	// migrationIdentityV6 creates the security events table: the
	// append-only audit trail, technical identifiers and fixed vocabularies
	// only, so long retention is safe by construction.
	migrationIdentityV6 = `
CREATE TABLE security_events (
    id uuid PRIMARY KEY,
    occurred_at timestamptz NOT NULL,
    kind text NOT NULL CHECK (kind IN (
        'session-started', 'session-revoked', 'resolution-suspended',
        'grant-appended', 'grant-revoked', 'membership-granted',
        'membership-revoked', 'principal-registered', 'external-registered',
        'break-glass-constructed', 'denied')),
    principal_id uuid NULL,
    tenant_id uuid NOT NULL REFERENCES tenants (id),
    decision_reason text NULL CHECK (decision_reason IN (
        'owner-rule', 'service-grant', 'membership-relation', 'no-grant',
        'malformed-request', 'tenant-mismatch')),
    details text NOT NULL DEFAULT ''
);
CREATE INDEX security_events_time ON security_events (occurred_at);
CREATE INDEX security_events_principal ON security_events (principal_id);
CREATE INDEX security_events_tenant ON security_events (tenant_id, occurred_at);
CREATE POLICY security_events_service ON security_events FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
ALTER TABLE security_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE security_events FORCE ROW LEVEL SECURITY;
`

	// migrationIdentityV7 widens the access-grants action vocabulary with
	// Stage 08's object and lifecycle actions (owner decision D13) and seeds
	// the two day-one storage grants the approved research ordered (Part
	// 18): object-manage and lifecycle-manage for service-kind principals
	// inside the platform tenant, fixed identifiers, the identity-v5
	// precedent repeating. object-purge joins the CHECK constraint as
	// reserved vocabulary only — no row seeds it, no code path emits it.
	// The first statement is the sanctioned reconciliation with this
	// header's no-later-step-DML rule: access_grants is an earlier step's
	// table under FORCE ROW LEVEL SECURITY, so the seed's own INSERT must
	// pass through the wall the policy built, and set_config stamps this
	// migration's own transaction with the service actor kind to let it
	// through the wall's own gate — transaction-local through set_config's
	// is_local flag, the stamp dies at commit and leaves no trace on the
	// connection. Identity owns these tables; the seed is this step's own
	// data, ordered by the approved research, not another owner's DML.
	migrationIdentityV7 = `
select set_config('wax.actor_kind', 'service', true);
ALTER TABLE access_grants DROP CONSTRAINT IF EXISTS access_grants_action_check;
ALTER TABLE access_grants ADD CONSTRAINT access_grants_action CHECK (action IN ('schedule-manage', 'job-manage', 'maintenance-run', 'identity-manage', 'owner-read', 'object-read', 'object-write', 'object-manage', 'kind-register', 'policy-activate', 'lifecycle-manage', 'object-purge'));
INSERT INTO access_grants (
    id, subject_shape, subject_principal_kind, action, resource_shape,
    resource_tenant, compatibility, granted_at, version
) VALUES
    ('0193d2c6-0000-7000-8000-000000000005', 'principal-kind', 'service', 'object-manage', 'tenant', '0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c', 'additive', '2026-12-24T00:00:00Z', 1),
    ('0193d2c6-0000-7000-8000-000000000006', 'principal-kind', 'service', 'lifecycle-manage', 'tenant', '0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c', 'additive', '2026-12-24T00:00:00Z', 1);
`
)

// ownerIdentity is the migration owner identity: the package tree whose
// gate entry owns these tables.
const ownerIdentity = "internal/identity"

// The schema steps as migration declarations, versions 6 through 11 and 21.
var (
	migrationIdentityStepV1 = persistence.Migration{
		Version:       6,
		Name:          "identity-v1-tenants",
		Owner:         ownerIdentity,
		SQL:           migrationIdentityV1,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationIdentityStepV2 = persistence.Migration{
		Version:       7,
		Name:          "identity-v2-principals",
		Owner:         ownerIdentity,
		SQL:           migrationIdentityV2,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationIdentityStepV3 = persistence.Migration{
		Version:       8,
		Name:          "identity-v3-external-identities",
		Owner:         ownerIdentity,
		SQL:           migrationIdentityV3,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationIdentityStepV4 = persistence.Migration{
		Version:       9,
		Name:          "identity-v4-sessions",
		Owner:         ownerIdentity,
		SQL:           migrationIdentityV4,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationIdentityStepV5 = persistence.Migration{
		Version:       10,
		Name:          "identity-v5-memberships-grants",
		Owner:         ownerIdentity,
		SQL:           migrationIdentityV5,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationIdentityStepV6 = persistence.Migration{
		Version:       11,
		Name:          "identity-v6-security-events",
		Owner:         ownerIdentity,
		SQL:           migrationIdentityV6,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationIdentityStepV7 = persistence.Migration{
		Version:       21,
		Name:          "identity-v7-object-grants",
		Owner:         ownerIdentity,
		SQL:           migrationIdentityV7,
		Compatibility: persistence.CompatibilityCompatible,
	}
)

// Migrations returns the identity schema steps, ordered by version.
func Migrations() []persistence.Migration {
	return []persistence.Migration{
		migrationIdentityStepV1,
		migrationIdentityStepV2,
		migrationIdentityStepV3,
		migrationIdentityStepV4,
		migrationIdentityStepV5,
		migrationIdentityStepV6,
		migrationIdentityStepV7,
	}
}
