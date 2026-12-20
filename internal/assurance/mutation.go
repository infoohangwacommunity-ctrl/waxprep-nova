package assurance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

// Mutation rule identifiers.
const (
	RuleMutationFloor     = "MUT-SCORE"
	RuleMutationNoMutants = "MUT-NOMUTANTS"
)

// Boolean identifier names, declared as named constants.
const (
	identTrue  = "true"
	identFalse = "false"
)

// MutationReport is the outcome for one mutated package.
type MutationReport struct {
	Package  string
	Total    int
	Killed   int
	Skipped  int
	Score    float64
	Survived []string
}

// MutationOptions control a mutation run.
type MutationOptions struct {
	// Root is the module root.
	Root string
	// MaxMutantsPerPackage caps how many mutants run per package; sites are
	// spread evenly across files so the cap does not bias one file.
	MaxMutantsPerPackage int
	// GoBinary is the go command; empty means "go".
	GoBinary string
	// TestTimeout bounds each mutant's test run.
	TestTimeout string
}

// The mutation run state lives under .wax: the lock marker that makes the run
// exclusive and crash-visible, the manifest recording every mutated file with
// the hash of its original content, and the backup directory holding those
// originals. A crash is repaired on the next run: the manifest is verified
// against the tree, mismatching files are restored from their backups, and a
// recovery that cannot be completed is an explicit failure, never a pass.
const (
	mutationMarker   = ".wax/.mutation-in-progress"
	mutationManifest = ".wax/.mutation-manifest.json"
	mutationBackups  = ".wax/.mutation-backup"
	mutationSchema   = 1
)

// mutationLock is the content of the marker: who holds the run.
type mutationLock struct {
	PID     int    `json:"pid"`
	Started string `json:"started"`
}

// mutationFileRecord is one mutated file: its module-relative path, the
// SHA-256 of its original content, and the backup holding those bytes.
type mutationFileRecord struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Backup string `json:"backup"`
}

// mutationManifest is the on-disk record of a run in progress.
type mutationManifestDoc struct {
	Schema int                  `json:"schema"`
	Files  []mutationFileRecord `json:"files"`
}

// mutationRun owns the exclusive lock and the crash-recovery state.
type mutationRun struct {
	root          string
	lockPath      string
	manifestPath  string
	backupDir     string
	manifest      mutationManifestDoc
	byPath        map[string]bool
	recoveredNote string
}

// CheckMutation runs built-in mutation testing over the packages configured
// in cfg.Mutation and enforces their score floors. Ordinary coverage proves
// statements executed; a mutation score proves the tests actually notice
// deliberate defects, which is what "the tests work" means.
//
// The run is exclusive and crash-safe. The lock marker is created atomically
// (O_CREATE|O_EXCL), so two concurrent runs cannot both start; an interrupted
// run is detected through the marker plus manifest, every recorded file is
// hash-verified against the tree and restored from its backup when needed,
// and a recovery that fails is reported as a failure rather than being
// reported as a successful mutation run. Restoration is verified
// byte-for-byte after every mutant and hash-verified across the whole tree
// before a pass is reported.
func CheckMutation(ctx context.Context, cfg *Config, opts MutationOptions) gate.CheckResult {
	res := gate.CheckResult{Name: "mutation", Status: gate.StatusPass}
	if cfg == nil || len(cfg.Mutation) == 0 {
		res.Detail = "no mutation floors configured; nothing to verify"
		return res
	}
	if opts.MaxMutantsPerPackage <= 0 {
		opts.MaxMutantsPerPackage = 50
	}
	if opts.TestTimeout == "" {
		opts.TestTimeout = "5m"
	}
	goBin := opts.GoBinary
	if goBin == "" {
		goBin = "go"
	}
	run, err := beginMutationRun(opts.Root)
	if err != nil {
		return errorResult("mutation", err)
	}
	defer run.abandon()
	var reports []MutationReport
	for _, pkgDir := range sortedMapKeys(cfg.Mutation) {
		floor := cfg.Mutation[pkgDir]
		report, err := mutatePackage(ctx, pkgDir, floor, opts, goBin, run)
		if err != nil {
			return errorResult("mutation", err)
		}
		reports = append(reports, report)
		if report.Total == 0 {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleMutationNoMutants,
				Severity: gate.SeverityMedium,
				Package:  pkgDir,
				Message:  "no viable mutants generated; the package has no mutable decision sites or no tests",
			})
			continue
		}
		if report.Score < floor {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleMutationFloor,
				Severity: gate.SeverityHigh,
				Package:  pkgDir,
				Message: fmt.Sprintf("mutation score %.1f%% is below the floor %.1f%% (%d of %d mutants survived)",
					report.Score, floor, report.Total-report.Killed-report.Skipped, report.Total),
			})
		}
	}
	if err := run.finish(); err != nil {
		return errorResult("mutation", err)
	}
	var detail []string
	for _, r := range reports {
		detail = append(detail, fmt.Sprintf("%s: %.1f%% (%d/%d killed, %d skipped)",
			r.Package, r.Score, r.Killed, r.Total, r.Skipped))
	}
	res.Detail = strings.Join(detail, "; ")
	if rec := run.recoveredNote; rec != "" {
		res.Detail = rec + "; " + res.Detail
	}
	return res
}

// acquireMutationLock atomically creates the lock marker. Creation with
// O_CREATE|O_EXCL is atomic: exactly one of two racing processes can create
// the file, so the other sees fs.ErrExist and must not run.
func acquireMutationLock(lockPath string) error {
	f, err := os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	enc, err := json.Marshal(mutationLock{PID: os.Getpid(), Started: time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(enc); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// markerHolder reads the marker and reports whether the recorded holder
// process is still alive. known is false when the marker cannot be read as a
// lock document; the caller treats that conservatively.
func markerHolder(lockPath string) (alive, known bool) {
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return false, false
	}
	var lock mutationLock
	if err := json.Unmarshal(data, &lock); err != nil || lock.PID <= 0 {
		return false, false
	}
	proc, err := os.FindProcess(lock.PID)
	if err != nil {
		return false, true
	}
	switch proc.Signal(syscall.Signal(0)) {
	case nil:
		return true, true
	case syscall.EPERM:
		return true, true // the process exists but belongs to another user
	}
	return false, true
}

// beginMutationRun acquires the exclusive lock, healing an interrupted
// previous run first: a marker whose holder died is stale, its manifest (if
// any) is hash-verified against the tree, and recorded files that no longer
// match their original hash are restored from their backups. A recovery that
// cannot be completed is an error, never a silent pass.
func beginMutationRun(root string) (*mutationRun, error) {
	run := &mutationRun{
		root:         root,
		lockPath:     filepath.Join(root, filepath.FromSlash(mutationMarker)),
		manifestPath: filepath.Join(root, filepath.FromSlash(mutationManifest)),
		backupDir:    filepath.Join(root, filepath.FromSlash(mutationBackups)),
		byPath:       make(map[string]bool),
	}
	if err := os.MkdirAll(filepath.Dir(run.lockPath), 0o755); err != nil {
		return nil, err
	}
	err := acquireMutationLock(run.lockPath)
	if errors.Is(err, fs.ErrExist) {
		alive, known := markerHolder(run.lockPath)
		if !known {
			return nil, fmt.Errorf("mutation marker %s is unreadable as a lock; a run may be in progress; investigate and remove it manually", mutationMarker)
		}
		if alive {
			return nil, fmt.Errorf("another mutation run holds the lock (%s); concurrent mutation runs are not allowed", mutationMarker)
		}
		// The holder died: recover what it left behind.
		recovered, hadManifest, err := recoverInterruptedRun(run)
		if err != nil {
			return nil, fmt.Errorf("mutation recovery failed; the run is not reported as successful: %w", err)
		}
		if err := os.Remove(run.lockPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if hadManifest {
			run.recoveredNote = fmt.Sprintf("recovered %d file(s) from an interrupted run", recovered)
		}
		// Re-acquire: a racing second process may have taken the lock.
		err = acquireMutationLock(run.lockPath)
		if err != nil {
			if errors.Is(err, fs.ErrExist) {
				return nil, fmt.Errorf("another mutation run holds the lock (%s); concurrent mutation runs are not allowed", mutationMarker)
			}
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	// Persist the (empty) manifest before any mutation so a crash at any
	// later point leaves a recoverable state on disk.
	if err := run.writeManifest(); err != nil {
		os.Remove(run.lockPath) //nolint:errcheck
		return nil, err
	}
	return run, nil
}

// recoverInterruptedRun verifies the recorded files against the tree and
// restores mismatching ones from their backups. It returns how many files
// were restored and whether a manifest existed at all.
func recoverInterruptedRun(run *mutationRun) (restored int, hadManifest bool, err error) {
	data, err := os.ReadFile(run.manifestPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// The holder died before the first manifest write: nothing was
			// mutated yet, so there is nothing to recover.
			return 0, false, nil
		}
		return 0, true, err
	}
	hadManifest = true
	var manifest mutationManifestDoc
	if err := json.Unmarshal(data, &manifest); err != nil {
		return 0, true, fmt.Errorf("manifest is malformed: %w; restore the tree from version control and remove %s", err, mutationMarker)
	}
	if manifest.Schema != mutationSchema {
		return 0, true, fmt.Errorf("manifest schema %d is not supported (want %d)", manifest.Schema, mutationSchema)
	}
	for _, rec := range manifest.Files {
		abs := filepath.Join(run.root, filepath.FromSlash(rec.Path))
		sum, err := fileSHA256(abs)
		if err != nil {
			return 0, true, fmt.Errorf("cannot hash %s during recovery: %w", rec.Path, err)
		}
		if sum == rec.SHA256 {
			continue
		}
		backup, err := os.ReadFile(filepath.Join(run.root, filepath.FromSlash(rec.Backup)))
		if err != nil {
			return 0, true, fmt.Errorf("%s is mutated but its backup is unavailable: %w", rec.Path, err)
		}
		if backupSum := fileSHA256Bytes(backup); backupSum != rec.SHA256 {
			return 0, true, fmt.Errorf("backup of %s does not match the recorded hash", rec.Path)
		}
		if err := os.WriteFile(abs, backup, 0o644); err != nil {
			return 0, true, err
		}
		sum, err = fileSHA256(abs)
		if err != nil || sum != rec.SHA256 {
			return 0, true, fmt.Errorf("restoration of %s could not be verified", rec.Path)
		}
		restored++
	}
	// Remove the stale recovery state; the new run writes a fresh manifest.
	if err := os.RemoveAll(run.backupDir); err != nil {
		return 0, true, err
	}
	if err := os.Remove(run.manifestPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, true, err
	}
	return restored, true, nil
}

// writeManifest persists the manifest atomically (temporary file plus rename)
// so a crash can never leave a half-written recovery record behind.
func (r *mutationRun) writeManifest() error {
	data, err := json.MarshalIndent(r.manifest, "", "  ")
	if err != nil {
		return err
	}
	tmp := r.manifestPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, r.manifestPath); err != nil {
		os.Remove(tmp) //nolint:errcheck
		return err
	}
	return nil
}

// registerFile records a file's original bytes: hash, backup and manifest
// entry are persisted before the first mutation is applied.
func (r *mutationRun) registerFile(abs, rel string) error {
	if _, ok := r.byPath[rel]; ok {
		return nil
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return err
	}
	sum := fileSHA256Bytes(data)
	if err := os.MkdirAll(r.backupDir, 0o755); err != nil {
		return err
	}
	backupRel := filepath.ToSlash(filepath.Join(mutationBackups,
		fmt.Sprintf("%03d-%s.orig", len(r.manifest.Files), filepath.Base(rel))))
	if err := os.WriteFile(filepath.Join(r.root, filepath.FromSlash(backupRel)), data, 0o644); err != nil {
		return err
	}
	r.manifest.Files = append(r.manifest.Files, mutationFileRecord{Path: rel, SHA256: sum, Backup: backupRel})
	r.byPath[rel] = true
	return r.writeManifest()
}

// verifyTree hash-verifies every recorded file against the tree: a pass is
// reported only when the tree matches every recorded original.
func (r *mutationRun) verifyTree() error {
	for _, rec := range r.manifest.Files {
		sum, err := fileSHA256(filepath.Join(r.root, filepath.FromSlash(rec.Path)))
		if err != nil {
			return err
		}
		if sum != rec.SHA256 {
			return fmt.Errorf("restoration of %s could not be verified after the run", rec.Path)
		}
	}
	return nil
}

// finish verifies the tree and removes the run state; the recovery artifacts
// stay behind whenever the run did not succeed.
func (r *mutationRun) finish() error {
	if err := r.verifyTree(); err != nil {
		return err
	}
	r.cleanup()
	return nil
}

// abandon is the failure path: the state stays on disk so the next run can
// recover, and the lock keeps blocking concurrent runs only while the
// holder lives; a dead holder is healed by the next beginMutationRun.
func (r *mutationRun) abandon() {}

// cleanup removes the marker, manifest and backups.
func (r *mutationRun) cleanup() {
	os.Remove(r.lockPath)     //nolint:errcheck
	os.Remove(r.manifestPath) //nolint:errcheck
	os.RemoveAll(r.backupDir) //nolint:errcheck
}

func sortedMapKeys(m map[string]float64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// mutationSite is one mutable decision point.
type mutationSite struct {
	file     string // absolute path
	rel      string // module-relative, slash-separated
	offset   int
	end      int
	from     string
	to       string
	describe string
}

// collectSites finds mutation sites in a package's production files.
func collectSites(root, pkgDir string) ([]mutationSite, error) {
	absDir := filepath.Join(root, filepath.FromSlash(pkgDir))
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return nil, err
	}
	var sites []mutationSite
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		abs := filepath.Join(absDir, name)
		src, err := os.ReadFile(abs)
		if err != nil {
			return nil, err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, abs, src, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BinaryExpr:
				from, to := mutationForOp(x.Op)
				if from == "" {
					return true
				}
				base := fset.Position(x.OpPos)
				sites = append(sites, mutationSite{
					file:     abs,
					rel:      pkgDir + "/" + name,
					offset:   base.Offset,
					end:      base.Offset + len(from),
					from:     from,
					to:       to,
					describe: fmt.Sprintf("%s:%d replace %s with %s", pkgDir+"/"+name, base.Line, from, to),
				})
			case *ast.Ident:
				if x.Name != identTrue && x.Name != identFalse {
					return true
				}
				if !isBooleanContext(file, x) {
					return true
				}
				base := fset.Position(x.Pos())
				to := identFalse
				if x.Name == identFalse {
					to = identTrue
				}
				sites = append(sites, mutationSite{
					file:     abs,
					rel:      pkgDir + "/" + name,
					offset:   base.Offset,
					end:      base.Offset + len(x.Name),
					from:     x.Name,
					to:       to,
					describe: fmt.Sprintf("%s:%d flip %s to %s", pkgDir+"/"+name, base.Line, x.Name, to),
				})
			}
			return true
		})
	}
	return sites, nil
}

// mutationForOp maps comparison and logical operators to their mutation.
func mutationForOp(op token.Token) (from, to string) {
	switch op {
	case token.LSS:
		return "<", "<="
	case token.LEQ:
		return "<=", "<"
	case token.GTR:
		return ">", ">="
	case token.GEQ:
		return ">=", ">"
	case token.EQL:
		return "==", "!="
	case token.NEQ:
		return "!=", "=="
	case token.LAND:
		return "&&", "||"
	case token.LOR:
		return "||", "&&"
	}
	return "", ""
}

// isBooleanContext reports whether the ident is used as a value rather than
// declared; flipping only makes sense for boolean literals in expressions.
func isBooleanContext(file *ast.File, id *ast.Ident) bool {
	return id.Obj == nil // a use, not a declaration
}

// mutatePackage mutates one package and returns its report.
func mutatePackage(ctx context.Context, pkgDir string, floor float64, opts MutationOptions, goBin string, run *mutationRun) (MutationReport, error) {
	report := MutationReport{Package: pkgDir}
	_ = floor
	sites, err := collectSites(opts.Root, pkgDir)
	if err != nil {
		return report, err
	}
	if len(sites) == 0 {
		return report, nil
	}
	sites = capSites(sites, opts.MaxMutantsPerPackage)
	// Cache original file bytes per file for guaranteed restoration.
	originals := make(map[string][]byte)
	restore := func(path string) error {
		orig, ok := originals[path]
		if !ok {
			return fmt.Errorf("no original bytes for %s", path)
		}
		if err := os.WriteFile(path, orig, 0o644); err != nil {
			return err
		}
		current, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, orig) {
			return fmt.Errorf("restoration of %s could not be verified", path)
		}
		return nil
	}
	for _, site := range sites {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if _, cached := originals[site.file]; !cached {
			// Record the file's original bytes before the first mutation so
			// an interrupted run can be recovered on the next start.
			if err := run.registerFile(site.file, site.rel); err != nil {
				return report, err
			}
			data, err := os.ReadFile(site.file)
			if err != nil {
				return report, err
			}
			originals[site.file] = data
		}
		src := originals[site.file]
		if site.end > len(src) || string(src[site.offset:site.end]) != site.from {
			// The file changed under us or the site is stale: skip safely.
			report.Skipped++
			continue
		}
		mutated := append(append([]byte{}, src[:site.offset]...), append([]byte(site.to), src[site.end:]...)...)
		if err := os.WriteFile(site.file, mutated, 0o644); err != nil {
			return report, err
		}
		killed, viable, err := runPackageTests(ctx, opts.Root, pkgDir, goBin, opts.TestTimeout)
		if rerr := restore(site.file); rerr != nil {
			return report, fmt.Errorf("mutation restore failed: %w", rerr)
		}
		if err != nil {
			return report, err
		}
		if !viable {
			// The mutant does not compile: excluded from the score.
			report.Skipped++
			continue
		}
		report.Total++
		if killed {
			report.Killed++
		} else {
			report.Survived = append(report.Survived, site.describe)
		}
	}
	if report.Total > 0 {
		report.Score = 100 * float64(report.Killed) / float64(report.Total)
	}
	return report, nil
}

// capSites evenly samples at most cap sites from the full list.
func capSites(sites []mutationSite, cap int) []mutationSite {
	if len(sites) <= cap {
		return sites
	}
	step := float64(len(sites)) / float64(cap)
	out := make([]mutationSite, 0, cap)
	for i := 0; i < cap; i++ {
		out = append(out, sites[int(float64(i)*step)])
	}
	return out
}

// runPackageTests runs the package tests and reports whether the mutant was
// killed (tests failed) and whether the mutant was viable (compiled).
func runPackageTests(ctx context.Context, root, pkgDir, goBin, timeout string) (killed, viable bool, err error) {
	runCtx, cancel := context.WithTimeout(ctx, parseDurationOrDefault(timeout))
	defer cancel()
	cmd := exec.CommandContext(runCtx, goBin, "test", "-count=1", "./"+pkgDir)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=")
	out, err := cmd.CombinedOutput()
	if runCtx.Err() != nil {
		return false, false, fmt.Errorf("mutant test run timed out for %s", pkgDir)
	}
	if strings.Contains(string(out), "[build failed]") {
		return false, false, nil
	}
	if err != nil {
		// Non-zero exit: at least one test failed, the mutant was killed.
		return true, true, nil
	}
	return false, true, nil
}

// parseDurationOrDefault parses a Go duration string, defaulting to 5m.
func parseDurationOrDefault(s string) time.Duration {
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d
	}
	return 5 * time.Minute
}

// fileSHA256 hashes a file's bytes.
func fileSHA256(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return fileSHA256Bytes(data), nil
}

// fileSHA256Bytes hashes the given bytes.
func fileSHA256Bytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
