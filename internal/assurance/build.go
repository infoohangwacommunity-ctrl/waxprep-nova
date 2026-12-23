package assurance

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

// Build rule identifiers.
const (
	RuleBuildCompile      = "BUILD-COMPILE"
	RuleBuildReproducible = "BUILD-REPRODUCIBLE"
)

// CheckBuild verifies the module builds with cgo off and that two
// consecutive -trimpath builds of the application binary are byte-identical,
// so a build that embeds unexplained environment data is caught.
//
// VCS stamping is off. The toolchain otherwise records the working tree's
// revision and dirty bit, and this gate runs inside the repository's own test
// suite: a transient fixture written by another package can flip that bit
// between the two builds and fail a build that reproduced perfectly. The stamp
// is explained environment data about the checkout rather than about the build,
// so excluding it narrows the comparison to the inputs the build controls.
func CheckBuild(ctx context.Context, root, goBinary string) gate.CheckResult {
	res := gate.CheckResult{Name: "build", Status: gate.StatusPass}
	goBin := goBinary
	if goBin == "" {
		goBin = "go"
	}
	build := func(target string) error {
		cmd := exec.CommandContext(ctx, goBin, "build", "-trimpath", "-buildvcs=false", "-o", target, "./cmd/waxprep")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "CGO_ENABLED=0", "GOPROXY=off")
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("compile: %v: %s", err, out.String())
		}
		return nil
	}
	tmp := filepath.Join(os.TempDir(), fmt.Sprintf("waxcheck-build-%d", os.Getpid()))
	first := tmp + "-a"
	second := tmp + "-b"
	defer os.Remove(first)
	defer os.Remove(second)
	if err := build(first); err != nil {
		res.Status = gate.StatusFail
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleBuildCompile,
			Severity: gate.SeverityHigh,
			Message:  err.Error(),
		})
		return res
	}
	if err := build(second); err != nil {
		res.Status = gate.StatusFail
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleBuildCompile,
			Severity: gate.SeverityHigh,
			Message:  err.Error(),
		})
		return res
	}
	a, errA := os.ReadFile(first)
	b, errB := os.ReadFile(second)
	if errA != nil || errB != nil || !bytes.Equal(a, b) {
		res.Status = gate.StatusFail
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleBuildReproducible,
			Severity: gate.SeverityHigh,
			Message:  "two consecutive -trimpath builds differ; the build is not reproducible",
		})
	}
	res.Detail = "cgo-off -trimpath build reproduced byte-identically"
	return res
}
