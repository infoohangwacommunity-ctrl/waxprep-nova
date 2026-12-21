package secrets

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// maxMaterialSize bounds one secret file/env value; 64 KiB. A credential
// larger than this is treated as a misconfiguration, never as material to
// buffer: readers are bounded so an oversized value is rejected before it can
// occupy memory.
const maxMaterialSize = 64 << 10

// Source is where Resolve acquires credential material from. A source owns
// one medium — files under a root directory, or the process environment —
// and answers a set of requirements with exactly one secret per requirement
// name. Sources never see a Policy: policy is enforced by Resolve around the
// delegation, so a source cannot silently weaken it.
type Source interface {
	Fetch(ctx context.Context, reqs []Requirement) (map[string]Secret, error)
}

// pathParentSegment names the path component that climbs to a parent
// directory. A requirement file containing it could escape the source root,
// so it is rejected outright rather than cleaned away.
const pathParentSegment = ".."

// validateRequirements rejects a requirement set that is invalid or carries a
// duplicate credential name. Validation happens before any I/O so a bad
// declaration fails without touching the medium the set names.
func validateRequirements(reqs []Requirement) error {
	seen := make(map[string]struct{}, len(reqs))
	for _, req := range reqs {
		if err := req.Validate(); err != nil {
			return err
		}
		if _, dup := seen[req.Name]; dup {
			return faults.New(faults.CategoryValidation, codeReqDuplicateName,
				fmt.Sprintf("requirement %q (consumer %q) is declared more than once", req.Name, req.Consumer))
		}
		seen[req.Name] = struct{}{}
	}
	return nil
}

// hasParentSegment reports whether rel contains a parent-directory
// component, on either separator convention, so an escape attempt cannot
// hide behind a separator the running platform does not prefer.
func hasParentSegment(rel string) bool {
	for _, segment := range strings.FieldsFunc(rel, isPathSeparator) {
		if segment == pathParentSegment {
			return true
		}
	}
	return false
}

// isPathSeparator reports whether r separates path components. Both the
// portable and the platform separator are recognised so the parent-segment
// check above stays honest wherever the binary runs.
func isPathSeparator(r rune) bool {
	return r == '/' || r == filepath.Separator
}

// trimOneTrailingNewline removes one trailing "\n" and the "\r" that may
// precede it. Credential files conventionally end with a single newline that
// is not part of the material; a second newline or a lone "\r" is material,
// because trimming it would silently change what the operator stored.
func trimOneTrailingNewline(material []byte) []byte {
	if len(material) == 0 || material[len(material)-1] != '\n' {
		return material
	}
	cut := len(material) - 1
	if cut > 0 && material[cut-1] == '\r' {
		cut--
	}
	return material[:cut]
}
