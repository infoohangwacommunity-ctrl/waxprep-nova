package identitymodel

import "time"

// The day-one grant set, seeded by the identity migrations into the
// PostgreSQL store and by the in-memory store at construction, so both
// stores are born with exactly the same access surface: service-kind
// principals inside the platform tenant may manage schedules, jobs,
// maintenance and identity bookkeeping. Everything else is denied — the
// blank check: access is created when its owner creates it.
//
// The grant identifiers are fixed values the migration SQL carries too; a
// store test asserts the two seeds agree, so drift between the DDL and this
// table fails a named test instead of a security review.
const (
	// DayOneGrantSchedule is the seeded schedule-management grant's fixed
	// identifier.
	DayOneGrantSchedule = "0193d2c6-0000-7000-8000-000000000001"
	// DayOneGrantJobs is the seeded job-management grant's fixed identifier.
	DayOneGrantJobs = "0193d2c6-0000-7000-8000-000000000002"
	// DayOneGrantMaintenance is the seeded maintenance grant's fixed
	// identifier.
	DayOneGrantMaintenance = "0193d2c6-0000-7000-8000-000000000003"
	// DayOneGrantIdentity is the seeded identity-bookkeeping grant's fixed
	// identifier.
	DayOneGrantIdentity = "0193d2c6-0000-7000-8000-000000000004"
)

// dayOneGrantedAt is the fixed timestamp the migration seeds carry.
var dayOneGrantedAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// PlatformTenantCreatedAt is the fixed creation time of the platform
// tenant's seeded row.
var PlatformTenantCreatedAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// DayOneGrantRecords returns the day-one grant set as complete records. The
// in-memory store seeds these at construction; the migrations seed the same
// rows in DDL, and the shared contract suite asserts both stores expose the
// same set.
func DayOneGrantRecords() []AccessGrant {
	grants := []AccessGrant{}
	for _, id := range []string{DayOneGrantSchedule, DayOneGrantJobs, DayOneGrantMaintenance, DayOneGrantIdentity} {
		grant := AccessGrant{
			ID:                   mustGrantID(id),
			SubjectShape:         SubjectPrincipalKind,
			SubjectPrincipalKind: KindService,
			ResourceShape:        ResourceTenant,
			ResourceTenant:       PlatformTenantID,
			Compatibility:        CompatibilityAdditive,
			GrantedAt:            dayOneGrantedAt,
			Version:              1,
		}
		switch id {
		case DayOneGrantSchedule:
			grant.Action = ActionScheduleManage
		case DayOneGrantJobs:
			grant.Action = ActionJobManage
		case DayOneGrantMaintenance:
			grant.Action = ActionMaintenanceRun
		case DayOneGrantIdentity:
			grant.Action = ActionIdentityManage
		}
		grants = append(grants, grant)
	}
	return grants
}

// PlatformTenantRecord returns the platform tenant's seeded record.
func PlatformTenantRecord() Tenant {
	return Tenant{ID: PlatformTenantID, CreatedAt: PlatformTenantCreatedAt, Version: 1}
}

// mustGrantID parses one of the fixed day-one grant identifiers or panics;
// the values are literals the migrations also carry, so a parse failure is a
// build-time defect.
func mustGrantID(s string) GrantID {
	id, err := parseUUID16(s)
	if err != nil {
		panic("identitymodel: a day-one grant identifier constant is not a UUID")
	}
	return GrantID(id)
}
