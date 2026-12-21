package secrets

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Requirement declares one credential a component needs: the credential's
// Name, the Consumer that will own the grant, and either the File the
// material is loaded from — relative to the source's root — or, when File is
// empty, the environment variable derived from the name. A requirement is
// configuration: where a credential lives. The material itself is the secret.
type Requirement struct {
	Name     string // credential name, e.g. "model-gateway-api-key"
	Consumer string // component that owns this requirement, e.g. "runtime"
	File     string // module or absolute-safe relative path under the source root; empty means env source
}

// Validate reports whether the requirement is well formed. Name and Consumer
// must be non-empty and not whitespace-only; File must be empty (the
// environment case), or a relative path that stays inside the source root —
// absolute paths and parent-directory segments are configuration faults,
// because either could point a loader outside the root the operator gave it.
func (r Requirement) Validate() error {
	if strings.TrimSpace(r.Name) == "" {
		return faults.New(faults.CategoryConfiguration, codeReqInvalidName,
			"a credential requirement needs a non-empty name")
	}
	if strings.TrimSpace(r.Consumer) == "" {
		return faults.New(faults.CategoryConfiguration, codeReqInvalidName,
			fmt.Sprintf("requirement %q needs a non-empty consumer", r.Name))
	}
	if r.File == "" {
		// No file location: the requirement is served from the environment,
		// subject to the environment policy Resolve enforces.
		return nil
	}
	if strings.TrimSpace(r.File) == "" {
		return faults.New(faults.CategoryConfiguration, codeReqInvalidFile,
			fmt.Sprintf("requirement %q has a whitespace-only file location", r.Name))
	}
	if filepath.IsAbs(r.File) {
		return faults.New(faults.CategoryConfiguration, codeReqInvalidFile,
			fmt.Sprintf("requirement %q must name a file inside the source root, not the absolute path %q", r.Name, r.File))
	}
	if hasParentSegment(r.File) {
		return faults.New(faults.CategoryConfiguration, codeReqInvalidFile,
			fmt.Sprintf("requirement %q must stay inside the source root: %q climbs above it", r.Name, r.File))
	}
	return nil
}

// Policy is the acquisition policy Resolve enforces around the configured
// source. Production runs closed on both counts: environment secrets are a
// development convenience (AllowEnvironmentSource false) and secret files
// must be readable by their owner alone (StrictPermissions true). The policy
// is enforced by Resolve, never by a source, so no source implementation can
// quietly relax it.
type Policy struct {
	AllowEnvironmentSource bool // false in production: env secrets are a development convenience
	StrictPermissions      bool // true in production: secret files must not be group/other readable
}
