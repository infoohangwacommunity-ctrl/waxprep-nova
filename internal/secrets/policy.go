package secrets

import (
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/config"
)

// PolicyFor is the one authoritative mechanism that derives the acquisition
// Policy from the validated deployment environment. A production environment
// runs closed on both counts: the environment source is forbidden, because
// process environments are where credentials leak into logs and dumps, and
// secret files must be readable by their owner alone. Development and test
// keep both conveniences, because a local environment is how a developer
// runs the application without provisioning files.
//
// Constructing a production policy by hand is a wiring defect this function
// exists to make unnecessary: callers never toggle the booleans themselves,
// they hand the environment over and receive the policy the environment
// requires. The configuration package validates the environment value before
// it reaches here, so an invalid environment cannot quietly select the
// permissive branch.
func PolicyFor(env config.Environment) Policy {
	if env == config.EnvironmentProduction {
		return Policy{
			AllowEnvironmentSource: false,
			StrictPermissions:      true,
		}
	}
	return Policy{
		AllowEnvironmentSource: true,
		StrictPermissions:      false,
	}
}

// FileSourceFor builds the file source that matches policy: permission
// enforcement on every read exactly when the policy demands it. The source
// and the policy therefore always agree, because both are derived from one
// call site instead of being assembled from separately remembered booleans.
// A strict policy yields a source that refuses a group/other-readable file
// from the same descriptor it reads, so the audit Resolve runs before the
// fetch and the read-time check cannot drift apart.
func FileSourceFor(root string, policy Policy) *FileSource {
	if policy.StrictPermissions {
		return NewFileSource(root, WithStrictPermissions())
	}
	return NewFileSource(root)
}
