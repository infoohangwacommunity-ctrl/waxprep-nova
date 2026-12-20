// Red-team evasion support: a twelve-hop relay across two packages. The
// interprocedural fixpoint used to stop after eight rounds, so a decision
// fed through a longer chain of helpers was silently never reached.
package rthop

// R01 through R12 are identity relays: content in, content out.
func R01(s string) string { return s }
func R02(s string) string { return R01(s) }
func R03(s string) string { return R02(s) }
func R04(s string) string { return R03(s) }
func R05(s string) string { return R04(s) }
func R06(s string) string { return R05(s) }
func R07(s string) string { return R06(s) }
func R08(s string) string { return R07(s) }
func R09(s string) string { return R08(s) }
func R10(s string) string { return R09(s) }
func R11(s string) string { return R10(s) }
func R12(s string) string { return R11(s) }
