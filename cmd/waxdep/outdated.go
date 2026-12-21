package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Fault codes of the listing path, stable and machine-greppable.
const (
	codeConfigLoad   = "DEP-CONFIG-FAILED"
	codeListUpdates  = "DEP-LIST-FAILED"
	codeDecodeStream = "DEP-DECODE-FAILED"
)

// Output markers of the outdated listing.
const (
	arrow              = " -> "
	markerUnapproved   = " (unapproved)"
	markerIndirect     = " (indirect)"
	formatOutdatedLine = "%s %s" + arrow + "%s"
)

// OutdatedReport describes one module with a newer version available.
// Approved and Indirect are orthogonal: an indirect module can carry a
// governed approval (golang.org/x/net did exactly that for GO-2026-7051),
// and a direct module can lack one.
type OutdatedReport struct {
	Module   string
	Current  string
	Update   string
	Approved bool // present in the contract's dependencies map
	Indirect bool // required only indirectly in the module graph
}

// moduleInfo is the subset of one `go list -m -json all` record the tool
// decides on.
type moduleInfo struct {
	Path     string        `json:"Path"`
	Main     bool          `json:"Main"`
	Indirect bool          `json:"Indirect"`
	Version  string        `json:"Version"`
	Update   *moduleUpdate `json:"Update"`
}

// moduleUpdate is the newer version go list reported for a module.
type moduleUpdate struct {
	Path    string `json:"Path"`
	Version string `json:"Version"`
}

// runOutdated executes the outdated subcommand against root: it lists the
// available updates through the injected lister and exits zero whenever the
// listing succeeded, because the workflow greps the printed lines and the
// governed count rather than the exit code.
func runOutdated(ctx context.Context, root string, count bool, list outdatedLister) (int, error) {
	reports, err := list(ctx, root)
	if err != nil {
		return exitFault, err
	}
	if _, err := printOutdated(reports, count); err != nil {
		return exitFault, err
	}
	return exitOK, nil
}

// listOutdated shells out to `go list -m -u -json all` in root, decodes the
// stream of module records, keeps the modules — direct AND indirect — with
// an available update, and returns them sorted by module path with each
// report's approval marked from the assurance contract loaded at root.
// Indirect modules are first-class: the vulnerability the nightly scan
// caught on the x/net module was an indirect one, so the report covers the
// whole module graph and the update strategy applies governed patch steps
// to indirect modules exactly as it does to direct ones. When `go
// list -u` cannot reach the module proxy the command fails honestly with a
// dependency fault, never an empty success.
func listOutdated(ctx context.Context, root string) ([]OutdatedReport, error) {
	cfg, err := assurance.LoadConfigOrDefault(ctx, root)
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryConfiguration, codeConfigLoad,
			"the assurance contract could not be loaded")
	}
	cmd := exec.CommandContext(ctx, toolGo, verbList, flagModules, flagUpdates, flagJSON, targetAll)
	cmd.Dir = root
	stdout, err := cmd.Output()
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryDependency, codeListUpdates,
			"go list -m -u could not resolve available updates; the module proxy may be unreachable")
	}
	mods, err := decodeModules(bytes.NewReader(stdout))
	if err != nil {
		return nil, err
	}
	return filterOutdated(mods, cfg.Dependencies), nil
}

// decodeModules decodes the concatenated stream of JSON objects that
// `go list -m -json` emits, one module record per object. A malformed stream
// is a validation fault, never a partial success: a truncated report must
// not be mistaken for an empty module graph.
func decodeModules(r io.Reader) ([]moduleInfo, error) {
	dec := json.NewDecoder(r)
	mods := []moduleInfo{}
	for {
		var mod moduleInfo
		err := dec.Decode(&mod)
		if errors.Is(err, io.EOF) {
			return mods, nil
		}
		if err != nil {
			return nil, faults.Wrap(err, faults.CategoryValidation, codeDecodeStream,
				"the go list module stream is not valid JSON")
		}
		mods = append(mods, mod)
	}
}

// filterOutdated keeps every module — direct or indirect — that carries an
// available update, marks each report's approval from the governed
// dependencies map of the contract and its place in the module graph, and
// returns the reports sorted by module path. A record whose update carries
// no version is not an update and is dropped. Presence in the map is the
// whole approval test: the contract's own validation has already rejected
// entries without a licensed approval.
func filterOutdated(mods []moduleInfo, dependencies map[string]string) []OutdatedReport {
	reports := []OutdatedReport{}
	for _, mod := range mods {
		if mod.Update == nil || mod.Update.Version == "" {
			continue
		}
		_, approved := dependencies[mod.Path]
		reports = append(reports, OutdatedReport{
			Module:   mod.Path,
			Current:  mod.Version,
			Update:   mod.Update.Version,
			Approved: approved,
			Indirect: mod.Indirect,
		})
	}
	sort.Slice(reports, func(i, j int) bool { return reports[i].Module < reports[j].Module })
	return reports
}

// printOutdated writes one line per report — "MODULE CURRENT -> UPDATE",
// marking the indirect modules of the graph and appending
// " (unapproved)" to every module without a governed approval — and returns
// the number of governed updates. With count=true it prints only that
// number: the CI job's gate value.
func printOutdated(reports []OutdatedReport, count bool) (int, error) {
	governed := governedCount(reports)
	if count {
		if _, err := fmt.Println(governed); err != nil {
			return governed, err
		}
		return governed, nil
	}
	for _, report := range reports {
		line := fmt.Sprintf(formatOutdatedLine, report.Module, report.Current, report.Update)
		if report.Indirect {
			line += markerIndirect
		}
		if !report.Approved {
			line += markerUnapproved
		}
		if _, err := fmt.Println(line); err != nil {
			return governed, err
		}
	}
	return governed, nil
}

// governedCount counts the approved updates in reports.
func governedCount(reports []OutdatedReport) int {
	governed := 0
	for _, report := range reports {
		if report.Approved {
			governed++
		}
	}
	return governed
}
