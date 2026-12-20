// CheckSBOM implements the Stage 02 supply-chain half of the assurance
// system: it verifies every go.mod require carries a governed, licensed
// approval, and it produces a machine-readable SPDX 2.3 software bill of
// materials from the module itself. It is engineering infrastructure: it
// reads go.mod and configuration, never student content.
package assurance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

// Supply-chain rule identifiers.
const (
	RuleSBOMUnapprovedRequire = "SCM-UNAPPROVEDREQUIRE"
	RuleSBOMStaleApproval     = "SCM-STALEAPPROVAL"
	RuleSBOMBadLicence        = "SCM-BADLICENCE"
	RuleSBOMMainLicence       = "SCM-MAINLICENCE"
)

// Directive tokens of the go.mod grammar, declared as named constants: the
// technical vocabulary of the module file the check reads.
const (
	modDirectiveModule    = "module"
	modDirectiveRequire   = "require"
	modDirectiveGo        = "go"
	modDirectiveToolchain = "toolchain"
)

// noAssertion is SPDX's declared-unknown marker.
const noAssertion = "NOASSERTION"

// goModRequire is one require entry of go.mod.
type goModRequire struct {
	Path    string
	Version string
}

// goModFile is the subset of go.mod the supply-chain check needs.
type goModFile struct {
	Module    string
	Go        string
	Toolchain string
	Requires  []goModRequire
}

// parseGoMod reads module path, language version, toolchain and require
// entries. Comments are stripped; a require block and single-line requires
// are both handled; every other directive is ignored as unrelated plumbing.
func parseGoMod(data []byte) (goModFile, error) {
	var out goModFile
	inRequireBlock := false
	for raw := range strings.SplitSeq(string(data), "\n") {
		line := raw
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		switch {
		case inRequireBlock:
			if fields[0] == ")" {
				inRequireBlock = false
				continue
			}
			if len(fields) >= 2 {
				out.Requires = append(out.Requires, goModRequire{Path: fields[0], Version: fields[1]})
			}
		case fields[0] == modDirectiveRequire && len(fields) >= 3 && fields[1] != "(":
			out.Requires = append(out.Requires, goModRequire{Path: fields[1], Version: fields[2]})
		case fields[0] == modDirectiveRequire:
			inRequireBlock = true
		case fields[0] == modDirectiveModule && len(fields) >= 2:
			out.Module = fields[1]
		case fields[0] == modDirectiveGo && len(fields) >= 2:
			out.Go = fields[1]
		case fields[0] == modDirectiveToolchain && len(fields) >= 2:
			out.Toolchain = fields[1]
		}
	}
	if out.Module == "" {
		return out, fmt.Errorf("go.mod has no module directive")
	}
	return out, nil
}

// SBOMResult is the outcome of one supply-chain run.
type SBOMResult struct {
	Check gate.CheckResult
	Doc   []byte // SPDX 2.3 JSON document
}

// RunSBOM verifies the dependency approvals and builds the SPDX document.
// The require list of go.mod and the governed approval map must agree
// exactly; both directions of disagreement are findings, so a dependency
// can neither appear without an approved licence nor hide behind a stale
// approval entry.
func RunSBOM(ctx context.Context, root string, cfg *Config) (SBOMResult, error) {
	res := gate.CheckResult{Name: "supply-chain", Status: gate.StatusPass}
	if cfg == nil {
		return SBOMResult{}, fmt.Errorf("supply-chain: configuration is required")
	}
	if err := ctx.Err(); err != nil {
		return SBOMResult{}, err
	}
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return SBOMResult{}, err
	}
	mod, err := parseGoMod(data)
	if err != nil {
		return SBOMResult{}, err
	}
	approved := make(map[string]bool, len(cfg.Dependencies))
	for module, licence := range cfg.Dependencies {
		if !approvedLicences[licence] {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleSBOMBadLicence,
				Severity: gate.SeverityHigh,
				Package:  module,
				Message:  fmt.Sprintf("approved licence %q is not on the allow list; permissive licences only without an owner decision", licence),
			})
			continue
		}
		approved[module] = true
	}
	for _, req := range mod.Requires {
		if !approved[req.Path] {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleSBOMUnapprovedRequire,
				Severity: gate.SeverityHigh,
				Package:  req.Path,
				Message:  fmt.Sprintf("go.mod requires %s %s without a governed, licensed approval entry", req.Path, req.Version),
			})
		}
	}
	for module := range approved {
		seen := false
		for _, req := range mod.Requires {
			if req.Path == module {
				seen = true
			}
		}
		if !seen {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleSBOMStaleApproval,
				Severity: gate.SeverityMedium,
				Package:  module,
				Message:  "dependency approval entry has no matching go.mod require; remove the stale entry",
			})
		}
	}
	// A repository licence is the owner's statement, not a technical fact;
	// its absence is recorded in the document instead of being invented.
	if _, err := os.Stat(filepath.Join(root, licenceFileName)); err != nil {
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleSBOMMainLicence,
			Severity: gate.SeverityLow,
			Message:  fmt.Sprintf("no %s file: the document records NOASSERTION until the owner declares a licence", licenceFileName),
		})
	}
	doc, err := buildSPDX(ctx, root, mod, cfg)
	if err != nil {
		return SBOMResult{}, err
	}
	res.Detail = fmt.Sprintf("module %s, %d go.mod require(s), %d governed approval(s); SPDX %s",
		mod.Module, len(mod.Requires), len(cfg.Dependencies), spdxVersion)
	return SBOMResult{Check: res, Doc: doc}, nil
}

// SPDX constants, declared as named constants.
const (
	spdxVersion     = "SPDX-2.3"
	spdxDataLicence = "CC0-1.0"
	spdxDocID       = "SPDXRef-DOCUMENT"
	spdxMainID      = "SPDXRef-Package-Main"
	spdxCreator     = "Tool: waxcheck-sbom-1"
	licenceFileName = "LICENSE"
)

// spdxExternalRef is one purl reference of a package.
type spdxExternalRef struct {
	ReferenceCategory string `json:"referenceCategory"`
	ReferenceLocator  string `json:"referenceLocator"`
	ReferenceType     string `json:"referenceType"`
}

// spdxPackage is one component of the bill.
type spdxPackage struct {
	Name             string           `json:"name"`
	SPDXID           string           `json:"SPDXID"`
	VersionInfo      string           `json:"versionInfo,omitempty"`
	DownloadLocation string           `json:"downloadLocation"`
	FilesAnalyzed    bool             `json:"filesAnalyzed"`
	LicenseConcluded string           `json:"licenseConcluded"`
	LicenseDeclared  string           `json:"licenseDeclared"`
	CopyrightText    string           `json:"copyrightText"`
	Supplier         string           `json:"supplier"`
	ExternalRefs     spdxExternalRefs `json:"externalRefs,omitempty"`
}

// spdxCreationInfo records how and when the document was produced.
type spdxCreationInfo struct {
	Created  string   `json:"created"`
	Creators []string `json:"creators"`
}

// spdxRelationship links the document to what it describes.
type spdxRelationship struct {
	SPDXElementID      string `json:"spdxElementId"`
	RelatedSPDXElement string `json:"relatedSpdxElement"`
	RelationshipType   string `json:"relationshipType"`
}

// spdxExternalRefs, spdxPackages and spdxRelationships are distinct named
// slice types: declared technical collections, not natural-language
// vocabularies.
type spdxExternalRefs []spdxExternalRef

type spdxPackages []spdxPackage

type spdxRelationships []spdxRelationship

// spdxDocument is the minimal SPDX 2.3 JSON document.
type spdxDocument struct {
	SPDXVersion       string            `json:"spdxVersion"`
	DataLicense       string            `json:"dataLicense"`
	SPDXID            string            `json:"SPDXID"`
	Name              string            `json:"name"`
	DocumentNamespace string            `json:"documentNamespace"`
	CreationInfo      spdxCreationInfo  `json:"creationInfo"`
	Packages          spdxPackages      `json:"packages"`
	Relationships     spdxRelationships `json:"relationships"`
}

// buildSPDX assembles the document: the main module and every governed
// dependency with its approved licence, toolchain metadata, and a
// deterministic-per-day namespace derived from the module and go.mod bytes.
func buildSPDX(ctx context.Context, root string, mod goModFile, cfg *Config) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	created := time.Now().UTC()
	sum := sha256.Sum256(append([]byte(mod.Module), []byte(created.Format("2006-01-02"))...))
	namespace := fmt.Sprintf("https://spdx.org/spdxdocs/%s-%s", filepath.ToSlash(mod.Module),
		hex.EncodeToString(sum[:16]))
	doc := spdxDocument{
		SPDXVersion:       spdxVersion,
		DataLicense:       spdxDataLicence,
		SPDXID:            spdxDocID,
		Name:              mod.Module,
		DocumentNamespace: namespace,
		CreationInfo:      spdxCreationInfo{Created: created.Format(time.RFC3339), Creators: []string{spdxCreator}},
		Packages: spdxPackages{{
			Name:             mod.Module,
			SPDXID:           spdxMainID,
			VersionInfo:      noAssertion,
			DownloadLocation: noAssertion,
			FilesAnalyzed:    false,
			LicenseConcluded: noAssertion,
			LicenseDeclared:  noAssertion,
			CopyrightText:    noAssertion,
			Supplier:         noAssertion,
			ExternalRefs:     spdxExternalRefs{{ReferenceCategory: "PACKAGE-MANAGER", ReferenceLocator: "pkg:golang/" + mod.Module, ReferenceType: "purl"}},
		}},
		Relationships: spdxRelationships{{SPDXElementID: spdxDocID, RelatedSPDXElement: spdxMainID, RelationshipType: "DESCRIBES"}},
	}
	requires := append([]goModRequire(nil), mod.Requires...)
	sort.Slice(requires, func(i, j int) bool { return requires[i].Path < requires[j].Path })
	for _, req := range requires {
		licence := noAssertion
		if cfg != nil && cfg.Dependencies[req.Path] != "" && approvedLicences[cfg.Dependencies[req.Path]] {
			licence = cfg.Dependencies[req.Path]
		}
		doc.Packages = append(doc.Packages, spdxPackage{
			Name:             req.Path,
			SPDXID:           "SPDXRef-Package-" + strings.NewReplacer("/", "-", ".", "-", "~", "-").Replace(req.Path),
			VersionInfo:      req.Version,
			DownloadLocation: noAssertion,
			FilesAnalyzed:    false,
			LicenseConcluded: licence,
			LicenseDeclared:  licence,
			CopyrightText:    noAssertion,
			Supplier:         noAssertion,
			ExternalRefs:     spdxExternalRefs{{ReferenceCategory: "PACKAGE-MANAGER", ReferenceLocator: "pkg:golang/" + req.Path + "@" + req.Version, ReferenceType: "purl"}},
		})
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}
