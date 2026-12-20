package hardcoding

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
)

// The taint engine answers one question: can a fixed decision in this code be
// reached by student-derived content? Values of the opaque provenance types
// are safe to pass around by design; the danger is strings derived from them
// (for example through Reveal, or raw field access inside the provenance
// package) reaching a decision predicate. Every such reach is a finding,
// regardless of how the other side of the comparison is spelled, so changing
// a literal into a constant, a lookup table, an encoding or a hash does not
// hide the behaviour.
//
// The engine tracks taint across function boundaries (including through
// helper packages, generic instantiations, interface implementations,
// channels and the standard-library accumulators), and treats a comparison
// between two tainted values as a data-versus-data check that stays clean —
// unless one side was laundered through a helper applied to a constant, in
// which case the call-site source condition exposes it.

const (
	// RuleTaintDecision: student-derived content reaches a fixed decision.
	RuleTaintDecision = "HCD-TAINTDECISION"
	// RuleLengthDecision: student content is cut or gated by byte count.
	RuleLengthDecision = "HCD-LENGTHDECISION"
	// RuleTaintHash: student content is hashed, a common lookup-key evasion.
	RuleTaintHash = "HCD-TAINTHASH"
	// RuleTaintNonConvergence: the taint engine's propagation did not reach
	// a fixed point within its derived budget. The analysis is incomplete, so
	// the detector reports it as a finding and fails closed instead of
	// silently under-approximating what content can reach.
	RuleTaintNonConvergence = "HCD-TAINTNONCONVERGENCE"
)

// ProvenanceImportPath is the import path of the opaque content types.
const ProvenanceImportPath = "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

// provenancePath is kept as an alias for internal use.
const provenancePath = ProvenanceImportPath

// Standard-library package paths that carry semantic meaning in the sink
// analysis, declared as named constants.
const (
	pkgStrings = "strings"
	pkgStrconv = "strconv"
	pkgFmt     = "fmt"
	pkgBytes   = "bytes"
	pkgRegexp  = "regexp"
	pkgSort    = "sort"
	pkgSlices  = "slices"
	nameRegexp = "Regexp"
	pkgOS      = "os"
)

// Derivation-only packages: encoding, serialising or formatting tainted
// content produces derived tainted content (the opposite direction — decoding
// a fixed literal — is a source-free operation the structural rules cover
// separately). Without this modelling, serialising student content and
// comparing the serialised bytes against a fixed value launders the taint.
const (
	pkgBase64 = "encoding/base64"
	pkgHex    = "encoding/hex"
	pkgJSON   = "encoding/json"
	pkgXML    = "encoding/xml"
	pkgGob    = "encoding/gob"
	pkgCSV    = "encoding/csv"
)

// derivationPackage reports whether pkg is a derivation-only package.
func derivationPackage(pkg string) bool {
	switch pkg {
	case pkgBase64, pkgHex, pkgJSON, pkgXML, pkgGob, pkgCSV:
		return true
	}
	return false
}

// opaqueNameSet is a distinct named type: a declared technical registry, not
// a natural-language vocabulary.
type opaqueNameSet map[string]bool

var opaqueTypeNames = opaqueNameSet{
	"StudentMessage": true, "StudentDocument": true, "StudentAttribute": true,
	"ModelInterpretation": true, "ModelText": true, "EvidenceBackedKnowledge": true,
	"OutboundText": true, "Prompt": true, "ProviderRequest": true,
}

// IsOpaqueType reports whether t is one of the opaque provenance types. It
// is exported for the architecture check, which enforces the Layer 1
// boundary on Reveal references using the same type knowledge.
func IsOpaqueType(t types.Type) bool { return isOpaqueType(t) }

// IsPlainStringType reports whether t is exactly the predeclared string
// type. It is exported for the architecture check, which uses the same type
// knowledge to require content-shaped names to carry declared types.
func IsPlainStringType(t types.Type) bool { return isPlainStringType(t) }

// isOpaqueType reports whether t is one of the opaque provenance types.
func isOpaqueType(t types.Type) bool {
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	if obj == nil || obj.Pkg() == nil {
		return false
	}
	return obj.Pkg().Path() == provenancePath && opaqueTypeNames[obj.Name()]
}

// isOpaqueReceiver reports whether t is an opaque value or pointer to one.
func isOpaqueReceiver(t types.Type) bool {
	if isOpaqueType(t) {
		return true
	}
	if ptr, ok := t.(*types.Pointer); ok {
		return isOpaqueType(ptr.Elem())
	}
	return false
}

// stringish reports whether t is a string or byte-slice kind.
func stringish(t types.Type) bool {
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return u.Info()&types.IsString != 0
	case *types.Slice:
		b, ok := u.Elem().Underlying().(*types.Basic)
		return ok && b.Kind() == types.Byte
	}
	return false
}

// funcInfo is the analysis record for one function or method.
type funcInfo struct {
	decl *ast.FuncDecl
	obj  *types.Func
	unit *PackageUnit
	// taintedParams marks flow-tainted parameters by index; the receiver is
	// index -1.
	taintedParams  map[int]bool
	returnsTainted bool
}

// fnCtx carries the type info and the flow-taint set while evaluating one
// function body.
type fnCtx struct {
	info *types.Info
	env  map[*types.Var]bool
}

type taintEngine struct {
	funcs    map[*types.Func]*funcInfo
	edges    []*callEdge
	findings []finding
	// nonConvSeen deduplicates non-convergence findings per function so the
	// repeated local analyses of the fixpoint report each function once.
	nonConvSeen map[string]bool
}

type callEdge struct {
	callee     *types.Func
	argTainted map[int]bool
	// ifaceTaint marks an interface method call: the callee is the interface
	// method itself and taint must reach every implementation.
	ifaceTaint bool
}

// finding is an internal finding; the public API converts it to gate findings.
type finding struct {
	rule     string
	severity string
	file     string
	line     int
	message  string
}

// runTaintAnalysis analyses every function, propagating taint summaries
// across call sites until stable, then collects sink findings.
func runTaintAnalysis(units []*PackageUnit) []finding {
	engine := newTaintEngine(units)
	engine.fixpoint(engine.summaryBudget())
	engine.collectSinks()
	return engine.findings
}

// newTaintEngine indexes every function of every analysed unit.
func newTaintEngine(units []*PackageUnit) *taintEngine {
	engine := &taintEngine{
		funcs:       make(map[*types.Func]*funcInfo),
		nonConvSeen: make(map[string]bool),
	}
	for _, unit := range units {
		for _, file := range unit.Files {
			for _, decl := range file.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				obj, _ := unit.Types.Defs[fd.Name].(*types.Func)
				if obj == nil {
					continue
				}
				engine.funcs[obj] = &funcInfo{
					decl:          fd,
					obj:           obj,
					unit:          unit,
					taintedParams: make(map[int]bool),
				}
			}
		}
	}
	return engine
}

// summaryBudget derives the maximum number of rounds the fixpoint can
// legitimately need. Every summary fact is a monotone bit — one per tainted
// parameter index, one per tainted receiver, one per returns-tainted flag —
// and each non-stable round flips at least one bit from false to true. A
// program therefore converges within (number of bits + 1) rounds, and a run
// that still changes after that budget is impossible unless the propagation
// itself is defective; the engine reports that case instead of stopping
// silently with an under-approximated analysis.
func (e *taintEngine) summaryBudget() int {
	budget := 2 // margin so an empty program is well-formed
	for _, f := range e.funcs {
		budget += 2 // returnsTainted bit and margin
		if sig, ok := f.obj.Type().(*types.Signature); ok {
			budget += sig.Params().Len()
			if sig.Recv() != nil {
				budget++ // receiver taint bit
			}
		} else {
			budget++ // conservatively count one parameter slot
		}
	}
	return budget
}

// fixpoint iterates local analysis and interprocedural propagation until no
// summary changes, bounded by the derived fact budget. Reaching the budget
// while summaries still change is a defect in the engine, not a property of
// the analysed program, and it is reported as a fail-closed finding.
func (e *taintEngine) fixpoint(roundBudget int) {
	for round := 1; ; round++ {
		if !e.propagateRound() {
			return
		}
		if round >= roundBudget {
			e.reportNonConvergence("(taint engine)", 0, fmt.Sprintf(
				"interprocedural taint propagation did not converge within %d rounds; the analysis is incomplete and fails closed", round))
			return
		}
	}
}

// propagateRound runs one round of local analysis plus interprocedural
// propagation and reports whether any summary changed.
func (e *taintEngine) propagateRound() bool {
	changed := false
	e.edges = e.edges[:0]
	for _, f := range e.funcs {
		ctx := e.localCtx(f)
		e.recordCallEdges(f, ctx)
		if e.returnsTainted(f, ctx) && !f.returnsTainted {
			f.returnsTainted = true
			changed = true
		}
	}
	// Interprocedural propagation from recorded call sites.
	for _, edge := range e.edges {
		info := e.funcs[edge.callee]
		if info == nil {
			continue
		}
		for idx, tainted := range edge.argTainted {
			if tainted && !info.taintedParams[idx] {
				info.taintedParams[idx] = true
				changed = true
			}
		}
	}
	// Interface dispatch: a tainted argument to an interface method call
	// seeds the same parameter in every implementation, using the real
	// taint environment of the call site. Without this, a rogue component
	// hides its comparison inside an implementation while the caller only
	// sees the interface.
	for _, edge := range e.edges {
		if !edge.ifaceTaint {
			continue
		}
		for impl := range e.implementations(edge.callee) {
			info := e.funcs[impl]
			if info == nil {
				continue
			}
			for idx, tainted := range edge.argTainted {
				if tainted && !info.taintedParams[idx] {
					info.taintedParams[idx] = true
					changed = true
				}
			}
		}
	}
	return changed
}

// reportNonConvergence appends the fail-closed non-convergence finding,
// deduplicated per location so the repeated analyses of the fixpoint report
// each site once.
func (e *taintEngine) reportNonConvergence(file string, line int, message string) {
	key := fmt.Sprintf("%s:%d", file, line)
	if e.nonConvSeen[key] {
		return
	}
	e.nonConvSeen[key] = true
	e.findings = append(e.findings, finding{
		rule:     RuleTaintNonConvergence,
		severity: "high",
		file:     file,
		line:     line,
		message:  message,
	})
}

// implementations returns the concrete methods in the analysed program that
// implement the given interface method.
func (e *taintEngine) implementations(ifaceMethod *types.Func) map[*types.Func]bool {
	out := make(map[*types.Func]bool)
	sig, ok := ifaceMethod.Type().(*types.Signature)
	if !ok {
		return out
	}
	recv := sig.Recv()
	if recv == nil {
		return out
	}
	iface, ok := recv.Type().Underlying().(*types.Interface)
	if !ok {
		return out
	}
	name := ifaceMethod.Name()
	for fn, info := range e.funcs {
		if info.decl.Recv == nil || fn.Name() != name {
			continue
		}
		implSig, ok := fn.Type().(*types.Signature)
		if !ok || implSig.Recv() == nil {
			continue
		}
		recvType := implSig.Recv().Type()
		if types.Implements(recvType, iface) || types.Implements(types.NewPointer(recvType), iface) {
			out[fn] = true
		}
	}
	return out
}

// localCtx computes the flow-taint set of variables inside one function,
// repeating the body walk until stable so declaration order does not matter.
func (e *taintEngine) localCtx(f *funcInfo) *fnCtx {
	return e.localCtxSweep(f, e.localMarkBudget(f)+2)
}

// localMarkBudget counts the variables one function body can ever mark, so
// the sweep's pass budget is derived from the body itself: each non-stable
// pass marks at least one new variable, so a sweep that still changes after
// every candidate has been marked is impossible and is reported.
func (e *taintEngine) localMarkBudget(f *funcInfo) int {
	count := 0
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if identVar(id, f.unit.Types) != nil {
				count++
			}
		}
		return true
	})
	return count
}

// localCtxSweep walks one function body repeatedly until no new variable is
// marked. Declaration order does not matter; the pass budget is derived from
// the number of markable variables plus a margin, and a sweep that cannot
// converge within it is reported once as a fail-closed finding for that
// function instead of silently running out of passes with an incomplete
// environment.
func (e *taintEngine) localCtxSweep(f *funcInfo, passBudget int) *fnCtx {
	ctx := &fnCtx{info: f.unit.Types, env: make(map[*types.Var]bool)}
	sig, ok := f.obj.Type().(*types.Signature)
	if !ok {
		return ctx
	}
	if sig.Recv() != nil && f.taintedParams[-1] {
		ctx.env[sig.Recv()] = true
	}
	if sig.Params() != nil {
		for i := 0; i < sig.Params().Len(); i++ {
			if f.taintedParams[i] {
				ctx.env[sig.Params().At(i)] = true
			}
		}
	}
	for pass := 0; pass < passBudget; pass++ {
		stable := true
		mark := func(v *types.Var) {
			if v != nil && !ctx.env[v] {
				ctx.env[v] = true
				stable = false
			}
		}
		ast.Inspect(f.decl.Body, func(n ast.Node) bool {
			switch st := n.(type) {
			case *ast.AssignStmt:
				if len(st.Lhs) == len(st.Rhs) {
					for i, lhs := range st.Lhs {
						if e.exprTainted(st.Rhs[i], ctx) {
							mark(identVar(lhs, ctx.info))
						}
					}
				} else {
					tainted := false
					for _, rhs := range st.Rhs {
						if e.exprTainted(rhs, ctx) {
							tainted = true
						}
					}
					if tainted {
						for _, lhs := range st.Lhs {
							mark(identVar(lhs, ctx.info))
						}
					}
				}
				// Pointer flushing: an already-tainted assigned variable
				// binds its &x constructor arguments (enc := gob.NewEncoder(&buf)),
				// and a tainted receiver writes derived content through pointer
				// arguments (n, err := dec.Decode(&out)). Both directions
				// over-approximate on the safe side: extra taint can only add
				// findings at real decision sinks, never remove one.
				for _, rhs := range st.Rhs {
					call, isCall := rhs.(*ast.CallExpr)
					if !isCall {
						continue
					}
					// Tainted content entering a stateful codec (gob.Encoder,
					// including inside if-init assignments) marks the carrier.
					if sel, isSel := call.Fun.(*ast.SelectorExpr); isSel {
						if selection, hasSel := ctx.info.Selections[sel]; hasSel && isStatefulCodec(selection.Recv()) {
							for _, arg := range call.Args {
								if e.exprTainted(arg, ctx) {
									mark(identVar(sel.X, ctx.info))
								}
							}
						}
					}
					for _, lhs := range st.Lhs {
						if v := identVar(lhs, ctx.info); v != nil && ctx.env[v] {
							e.flushPointerArgs(call, ctx, mark)
							break
						}
					}
					if sel, isSel := call.Fun.(*ast.SelectorExpr); isSel && e.exprTainted(sel.X, ctx) {
						e.flushPointerArgs(call, ctx, mark)
					}
				}
			case *ast.RangeStmt:
				if e.exprTainted(st.X, ctx) {
					mark(identVar(st.Key, ctx.info))
					mark(identVar(st.Value, ctx.info))
				}
			case *ast.SendStmt:
				// A send of tainted content taints the channel; a later
				// receive then carries the taint.
				if e.exprTainted(st.Value, ctx) {
					mark(identVar(st.Chan, ctx.info))
				}
			case *ast.ExprStmt:
				// Writing tainted content into a strings.Builder or
				// bytes.Buffer taints the accumulator; its String/Bytes
				// results then carry the taint.
				if call, ok := st.X.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						if selection, ok := ctx.info.Selections[sel]; ok {
							recv := selection.Recv()
							if isStatefulStringBuilder(recv) {
								switch sel.Sel.Name {
								case symWriteString, symWrite, symWriteByte, symWriteRune:
									for _, arg := range call.Args {
										if e.exprTainted(arg, ctx) {
											mark(identVar(sel.X, ctx.info))
										}
									}
								}
							} else if isStatefulCodec(recv) {
								// Tainted content entering a codec (gob.Encoder)
								// taints the carrier, and a tainted carrier
								// (gob.Decoder) flushes derived content through
								// pointer arguments.
								for _, arg := range call.Args {
									if e.exprTainted(arg, ctx) {
										mark(identVar(sel.X, ctx.info))
									}
								}
							}
							if e.exprTainted(sel.X, ctx) {
								e.flushPointerArgs(call, ctx, mark)
							}
						}
					}
				}
			}
			return true
		})
		if stable {
			return ctx
		}
	}
	pos := f.unit.Fset.Position(f.decl.Pos())
	e.reportNonConvergence(filepath.Join(f.unit.Dir, filepath.Base(pos.Filename)), pos.Line, fmt.Sprintf(
		"local taint propagation in %s did not converge within %d passes; the analysis is incomplete and fails closed",
		f.obj.Name(), passBudget))
	return ctx
}

// flushPointerArgs marks the variables behind &x call arguments: stateful
// constructors bind the pointed-to variable (gob.NewEncoder(&buf)), and
// decoders write derived content through the pointer (dec.Decode(&out)).
func (e *taintEngine) flushPointerArgs(call *ast.CallExpr, ctx *fnCtx, mark func(*types.Var)) {
	for _, arg := range call.Args {
		if unary, ok := arg.(*ast.UnaryExpr); ok && unary.Op == token.AND {
			if v := identVar(unary.X, ctx.info); v != nil {
				mark(v)
			}
		}
	}
}

// isStatefulCodec reports whether t is a gob encoder or decoder: a stateful
// standard-library carrier whose constructor binds a pointed-to variable and
// whose methods move derived content in and out of pointer arguments.
func isStatefulCodec(t types.Type) bool {
	named, ok := t.(*types.Named)
	if !ok {
		if ptr, isPtr := t.(*types.Pointer); isPtr {
			named, ok = ptr.Elem().(*types.Named)
		}
		if !ok {
			return false
		}
	}
	obj := named.Obj()
	if obj == nil || obj.Pkg() == nil {
		return false
	}
	return obj.Pkg().Path() == pkgGob && (obj.Name() == nameEncoder || obj.Name() == nameDecoder)
}

// recordCallEdges records argument taint at every call site for
// interprocedural propagation.
func (e *taintEngine) recordCallEdges(f *funcInfo, ctx *fnCtx) {
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		callee := calleeFunc(call, ctx.info)
		if callee == nil {
			return true
		}
		edge := &callEdge{callee: callee, argTainted: make(map[int]bool)}
		for i, arg := range call.Args {
			if e.exprTainted(arg, ctx) {
				edge.argTainted[i] = true
			}
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if selection, ok := ctx.info.Selections[sel]; ok && selection.Recv() != nil {
				if e.exprTainted(sel.X, ctx) {
					edge.argTainted[-1] = true
				}
			}
			// Interface method calls cannot be resolved to one
			// implementation; mark the edge so the fixpoint seeds every
			// implementation.
			if selection, hasSel := ctx.info.Selections[sel]; hasSel {
				if _, isIface := selection.Recv().Underlying().(*types.Interface); isIface {
					edge.ifaceTaint = true
				}
			}
		}
		if len(edge.argTainted) > 0 || edge.ifaceTaint {
			e.edges = append(e.edges, edge)
		}
		return true
	})
}

// returnsTainted reports whether any return statement returns a tainted value.
func (e *taintEngine) returnsTainted(f *funcInfo, ctx *fnCtx) bool {
	found := false
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		if ret, ok := n.(*ast.ReturnStmt); ok && !found {
			for _, res := range ret.Results {
				if e.exprTainted(res, ctx) {
					found = true
				}
			}
		}
		return true
	})
	return found
}

// exprTainted evaluates whether an expression is a flow-tainted string-ish
// value: derived from opaque content or from another tainted value.
func (e *taintEngine) exprTainted(expr ast.Expr, ctx *fnCtx) bool {
	switch x := expr.(type) {
	case *ast.ParenExpr:
		return e.exprTainted(x.X, ctx)
	case *ast.Ident:
		if v := identVar(x, ctx.info); v != nil {
			return ctx.env[v]
		}
		return false
	case *ast.SelectorExpr:
		return e.selectorTainted(x, ctx)
	case *ast.CallExpr:
		return e.callResultTainted(x, ctx)
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			return e.exprTainted(x.X, ctx) || e.exprTainted(x.Y, ctx)
		}
		return false
	case *ast.UnaryExpr:
		if x.Op == token.AND || x.Op == token.ARROW {
			return e.exprTainted(x.X, ctx)
		}
		return false
	case *ast.IndexExpr:
		return e.exprTainted(x.X, ctx)
	case *ast.SliceExpr:
		return e.exprTainted(x.X, ctx)
	case *ast.StarExpr:
		return e.exprTainted(x.X, ctx)
	case *ast.CompositeLit:
		for _, elt := range x.Elts {
			if e.exprTainted(elt, ctx) {
				return true
			}
		}
		return false
	case *ast.TypeAssertExpr:
		return e.exprTainted(x.X, ctx)
	case *ast.KeyValueExpr:
		return e.exprTainted(x.Value, ctx)
	}
	return false
}

// selectorTainted: a field read is tainted when the field is a plain string
// (content fields; typed fields such as source identifiers are metadata) and
// the receiver is tainted or is an opaque value (the latter applies inside
// the provenance package, where raw fields are visible).
func (e *taintEngine) selectorTainted(sel *ast.SelectorExpr, ctx *fnCtx) bool {
	// Constants are never runtime content.
	if tv, ok := ctx.info.Types[sel]; ok && tv.Value != nil {
		return false
	}
	fieldType := ctx.info.TypeOf(sel)
	if fieldType == nil || !isPlainStringType(fieldType) {
		return false
	}
	// Tainted receiver of any struct type propagates to its string fields.
	if e.exprTainted(sel.X, ctx) {
		return true
	}
	// Opaque receiver: its plain-string fields are raw content by construction.
	recvType := ctx.info.TypeOf(sel.X)
	if recvType != nil && isOpaqueReceiver(recvType) {
		return true
	}
	return false
}

// callResultTainted decides whether a call yields a tainted value.
func (e *taintEngine) callResultTainted(call *ast.CallExpr, ctx *fnCtx) bool {
	// Conversion to a string-ish type propagates taint.
	if fun := ctx.info.TypeOf(call.Fun); isTypeExpression(call.Fun, ctx.info) {
		if len(call.Args) == 1 && stringish(fun) {
			return e.exprTainted(call.Args[0], ctx)
		}
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		// Local or built-in function call.
		if id, ok := call.Fun.(*ast.Ident); ok {
			if id.Name == symAppend {
				for _, arg := range call.Args {
					if e.exprTainted(arg, ctx) {
						return true
					}
				}
			}
			if fn, ok := ctx.info.Uses[id].(*types.Func); ok {
				return e.moduleCallTainted(fn, call, ctx)
			}
		}
		return false
	}
	// Method call.
	if selection, ok := ctx.info.Selections[sel]; ok {
		recv := selection.Recv()
		if isStatefulStringBuilder(recv) {
			// strings.Builder and bytes.Buffer accumulate written content:
			// writing tainted data taints the builder, and String/Bytes
			// return what was written.
			switch sel.Sel.Name {
			case symString, symBytes:
				return e.exprTainted(sel.X, ctx)
			case symWriteString, symWrite, symWriteByte, symWriteRune:
				return false
			}
			return false
		}
		if isOpaqueReceiver(recv) {
			// Reveal produces raw content; other methods on opaque values
			// return metadata or new opaque values, neither of which is a
			// flow-tainted string.
			return sel.Sel.Name == symReveal
		}
		if fn, ok := selection.Obj().(*types.Func); ok {
			// A method on a standard-library derivation type (base64 and hex
			// encodings) derives tainted content from tainted input; the source
			// condition keeps constant-only calls untainted.
			if fn.Pkg() != nil && derivationPackage(fn.Pkg().Path()) {
				for _, arg := range call.Args {
					if e.exprTainted(arg, ctx) {
						return true
					}
					if t := ctx.info.TypeOf(arg); t != nil && isOpaqueType(t) {
						return true
					}
				}
				return false
			}
			return e.moduleCallTainted(fn, call, ctx)
		}
		return false
	}
	// Package-qualified call to another module package: the callee's summary
	// decides, and it only counts when this call site actually supplies a
	// taint source, so laundering a constant through a helper does not make
	// the constant tainted.
	if fn, ok := ctx.info.Uses[sel.Sel].(*types.Func); ok {
		if _, known := e.funcs[fn]; known {
			return e.moduleCallTainted(fn, call, ctx)
		}
	}
	pkg := packageOfSelector(sel, ctx.info)
	switch pkg {
	case pkgStrings, pkgStrconv, pkgFmt, pkgBytes:
		// Pure derivations propagate taint; matchers are sinks, not values.
		switch sel.Sel.Name {
		case symContains, symHasPrefix, symHasSuffix, symEqualFold, symIndex,
			symIndexAny, symIndexRune, symIndexFunc, symContainsAny, symContainsRune,
			symCompare, symCount:
			return false
		}
		for _, arg := range call.Args {
			if e.exprTainted(arg, ctx) {
				return true
			}
		}
		return false
	case pkgBase64, pkgHex, pkgJSON, pkgXML, pkgGob, pkgCSV:
		// Serialising and encoding tainted content derives tainted content;
		// without this, comparing serialised bytes against a fixed value
		// launders the taint. The source condition keeps constant-only calls
		// (decoding fixed literals) untainted; those belong to the structural
		// engine's encoded-vocabulary rules.
		for _, arg := range call.Args {
			if e.exprTainted(arg, ctx) {
				return true
			}
			if t := ctx.info.TypeOf(arg); t != nil && isOpaqueType(t) {
				return true
			}
		}
		return false
	}
	return false
}

// moduleCallTainted decides the result of a call into a module function:
// tainted only when the callee's summary says it returns taint AND this call
// site supplies a taint source (a flow-tainted argument or an argument of an
// opaque provenance type). Without the source condition, a helper applied to
// a constant would inherit taint and comparisons through it would look like
// sanctioned data-vs-data checks.
func (e *taintEngine) moduleCallTainted(fn *types.Func, call *ast.CallExpr, ctx *fnCtx) bool {
	info := e.funcs[fn]
	if info == nil || !info.returnsTainted {
		return false
	}
	for _, arg := range call.Args {
		if e.exprTainted(arg, ctx) {
			return true
		}
		if t := ctx.info.TypeOf(arg); t != nil && isOpaqueType(t) {
			return true
		}
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if selection, ok := ctx.info.Selections[sel]; ok && selection.Recv() != nil {
			if e.exprTainted(sel.X, ctx) {
				return true
			}
			if t := ctx.info.TypeOf(sel.X); t != nil && isOpaqueType(t) {
				return true
			}
		}
	}
	return false
}

// isStatefulStringBuilder reports whether t is strings.Builder or
// bytes.Buffer (or a pointer to either): the standard-library accumulators
// that can launder content through internal state.
func isStatefulStringBuilder(t types.Type) bool {
	named, ok := t.(*types.Named)
	if !ok {
		if ptr, isPtr := t.(*types.Pointer); isPtr {
			named, ok = ptr.Elem().(*types.Named)
		}
		if !ok {
			return false
		}
	}
	obj := named.Obj()
	if obj == nil || obj.Pkg() == nil {
		return false
	}
	path := obj.Pkg().Path()
	name := obj.Name()
	return (path == pkgStrings && name == nameBuilder) || (path == pkgBytes && name == nameBuffer)
}

// collectSinks walks every function with the final summaries and records all
// decision predicates that tainted content can reach.
func (e *taintEngine) collectSinks() {
	for _, f := range e.funcs {
		ctx := e.localCtx(f)
		ast.Inspect(f.decl.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BinaryExpr:
				e.checkBinary(x, f, ctx)
			case *ast.SwitchStmt:
				if x.Tag != nil && e.exprTainted(x.Tag, ctx) {
					e.report(f, x, RuleTaintDecision, "student-derived content reaches a switch decision")
				}
			case *ast.CaseClause:
				for _, expr := range x.List {
					if e.exprTainted(expr, ctx) {
						e.report(f, x, RuleTaintDecision, "student-derived content reaches a case comparison")
					}
				}
			case *ast.IndexExpr:
				if e.exprTainted(x.Index, ctx) {
					e.report(f, x, RuleTaintDecision, "student-derived content is used as a lookup key")
				}
			case *ast.CallExpr:
				e.checkCallSink(x, f, ctx)
			}
			return true
		})
	}
}

func (e *taintEngine) checkBinary(x *ast.BinaryExpr, f *funcInfo, ctx *fnCtx) {
	switch x.Op {
	case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
	default:
		return
	}
	// A byte-count threshold over student content is its own rule.
	for _, side := range []ast.Expr{x.X, x.Y} {
		if call, ok := side.(*ast.CallExpr); ok && isBuiltinLen(call, ctx.info) {
			for _, arg := range call.Args {
				if e.exprTainted(arg, ctx) {
					e.report(f, x, RuleLengthDecision,
						"student content is gated by a byte count; size policy belongs to a governed edge")
					return
				}
			}
		}
	}
	left, right := e.exprTainted(x.X, ctx), e.exprTainted(x.Y, ctx)
	// Content compared with content is an equality check between two pieces of
	// runtime data, not a fixed classification: a fixed decision needs a fixed
	// side (a literal, constant or collection), and none of those can be
	// flow-tainted. Both-sides-tainted comparisons stay clean.
	if left && right {
		return
	}
	if left || right {
		e.report(f, x, RuleTaintDecision,
			"student-derived content reaches a fixed comparison; interpretation belongs to the model path, not the code")
	}
}

func (e *taintEngine) checkCallSink(call *ast.CallExpr, f *funcInfo, ctx *fnCtx) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	anyArgTainted := func() bool {
		for _, arg := range call.Args {
			if e.exprTainted(arg, ctx) {
				return true
			}
		}
		return false
	}
	// Method call on a compiled regexp.
	if selection, ok := ctx.info.Selections[sel]; ok {
		recv := selection.Recv()
		if isRegexpType(recv) {
			switch sel.Sel.Name {
			case symMatchString, symMatch, symFindSubmatch, symFindSubmatchIndex,
				symFindString, symFindStringIndex, symFind, symFindIndex:
				if len(call.Args) > 0 && e.exprTainted(call.Args[0], ctx) {
					e.report(f, call, RuleTaintDecision,
						"student-derived content is matched against a fixed regular expression")
				}
			}
		}
		return
	}
	pkg := packageOfSelector(sel, ctx.info)
	switch pkg {
	case pkgStrings, pkgBytes:
		switch sel.Sel.Name {
		case symContains, symHasPrefix, symHasSuffix, symEqualFold, symContainsAny,
			symContainsRune, symIndex, symIndexAny, symIndexRune, symIndexFunc, symCompare,
			symCount, symEqual:
			if anyArgTainted() {
				e.report(f, call, RuleTaintDecision,
					"student-derived content is matched against a fixed phrase check")
			}
		}
	case pkgRegexp:
		switch sel.Sel.Name {
		case symMatch, symMatchString:
			if len(call.Args) > 1 && e.exprTainted(call.Args[1], ctx) {
				e.report(f, call, RuleTaintDecision,
					"student-derived content is matched against a fixed regular expression")
			}
		}
	case pkgSort:
		switch sel.Sel.Name {
		case symSearchStrings, symSearchInts, symSearchFloat64s:
			if len(call.Args) > 1 && e.exprTainted(call.Args[1], ctx) {
				e.report(f, call, RuleTaintDecision,
					"student-derived content is looked up in a fixed sorted table")
			}
		}
	case pkgSlices:
		switch sel.Sel.Name {
		case symSlicesContains, symSlicesIndex, symIndexFunc, symContainsFunc:
			if len(call.Args) > 1 && e.exprTainted(call.Args[1], ctx) {
				e.report(f, call, RuleTaintDecision,
					"student-derived content is looked up in a fixed collection")
			}
		}
	case "hash/fnv", "hash/crc32", "hash/crc64", "hash/adler32",
		"crypto/md5", "crypto/sha1", "crypto/sha256", "crypto/sha512":
		if anyArgTainted() {
			e.report(f, call, RuleTaintHash,
				"student-derived content is hashed, a common lookup-key evasion")
		}
	case "reflect":
		switch sel.Sel.Name {
		case symDeepEqual, symEqual:
			if anyArgTainted() {
				e.report(f, call, RuleTaintDecision,
					"student-derived content is compared through reflection")
			}
		}
	case "errors":
		if sel.Sel.Name == symIs && anyArgTainted() {
			e.report(f, call, RuleTaintDecision,
				"student-derived content is dispatched through an error sentinel comparison")
		}
	}
}

func (e *taintEngine) report(f *funcInfo, node ast.Node, rule, message string) {
	pos := f.unit.Fset.Position(node.Pos())
	severity := "high"
	if rule == RuleLengthDecision || rule == RuleTaintHash {
		severity = "medium"
	}
	e.findings = append(e.findings, finding{
		rule:     rule,
		severity: severity,
		file:     filepath.Join(f.unit.Dir, filepath.Base(pos.Filename)),
		line:     pos.Line,
		message:  message,
	})
}

// identVar resolves an identifier to its *types.Var when it is a variable.
func identVar(expr ast.Expr, info *types.Info) *types.Var {
	id, ok := expr.(*ast.Ident)
	if !ok {
		return nil
	}
	if v, ok := info.Uses[id].(*types.Var); ok {
		return v
	}
	if v, ok := info.Defs[id].(*types.Var); ok {
		return v
	}
	return nil
}

// calleeFunc resolves the *types.Func a call invokes, or nil. Generic
// instantiations (f[T](...) and pkg.f[T](...)) are unwrapped to the generic
// function.
func calleeFunc(call *ast.CallExpr, info *types.Info) *types.Func {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if fn, ok := info.Uses[fun].(*types.Func); ok {
			return fn
		}
	case *ast.IndexExpr:
		return calleeFunc(&ast.CallExpr{Fun: fun.X}, info)
	case *ast.IndexListExpr:
		return calleeFunc(&ast.CallExpr{Fun: fun.X}, info)
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[fun]; ok {
			if fn, ok := selection.Obj().(*types.Func); ok {
				return fn
			}
		}
		if fn, ok := info.Uses[fun.Sel].(*types.Func); ok {
			return fn
		}
	}
	return nil
}

// isTypeExpression reports whether the call is a type conversion. Generic
// instantiations are calls, not conversions.
func isTypeExpression(fun ast.Expr, info *types.Info) bool {
	switch f := fun.(type) {
	case *ast.Ident:
		_, isType := info.Uses[f].(*types.TypeName)
		return isType
	case *ast.SelectorExpr:
		if _, hasSelection := info.Selections[f]; hasSelection {
			return false
		}
		_, isType := info.Uses[f.Sel].(*types.TypeName)
		return isType
	case *ast.IndexExpr:
		if id, isIdent := f.X.(*ast.Ident); isIdent {
			if _, isFunc := info.Uses[id].(*types.Func); isFunc {
				return false
			}
		}
		if sel, isSel := f.X.(*ast.SelectorExpr); isSel {
			if _, isFunc := info.Uses[sel.Sel].(*types.Func); isFunc {
				return false
			}
		}
		return isTypeExpression(f.X, info)
	case *ast.IndexListExpr:
		if id, isIdent := f.X.(*ast.Ident); isIdent {
			if _, isFunc := info.Uses[id].(*types.Func); isFunc {
				return false
			}
		}
		if sel, isSel := f.X.(*ast.SelectorExpr); isSel {
			if _, isFunc := info.Uses[sel.Sel].(*types.Func); isFunc {
				return false
			}
		}
		return isTypeExpression(f.X, info)
	case *ast.ArrayType, *ast.MapType, *ast.StarExpr, *ast.ParenExpr:
		return true
	}
	return false
}

// isBuiltinLen reports whether the call is the len builtin. The go/types
// checker records builtins in Uses as *types.Builtin.
func isBuiltinLen(call *ast.CallExpr, info *types.Info) bool {
	id, ok := call.Fun.(*ast.Ident)
	if !ok || id.Name != symLen {
		return false
	}
	_, isBuiltin := info.Uses[id].(*types.Builtin)
	return isBuiltin
}

// packageOfSelector returns the import path of the package whose member the
// selector references, or "" when it is not package-qualified.
func packageOfSelector(sel *ast.SelectorExpr, info *types.Info) string {
	obj := info.Uses[sel.Sel]
	if obj == nil || obj.Pkg() == nil {
		return ""
	}
	if _, hasSelection := info.Selections[sel]; hasSelection {
		return ""
	}
	return obj.Pkg().Path()
}

// isRegexpType reports whether t is regexp.Regexp.
func isRegexpType(t types.Type) bool {
	named, ok := t.(*types.Named)
	if !ok {
		if ptr, isPtr := t.(*types.Pointer); isPtr {
			named, ok = ptr.Elem().(*types.Named)
		}
		if !ok {
			return false
		}
	}
	obj := named.Obj()
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == pkgRegexp && obj.Name() == nameRegexp
}

// ensure fmt stays imported for future diagnostics in this file.
var _ = fmt.Sprintf
