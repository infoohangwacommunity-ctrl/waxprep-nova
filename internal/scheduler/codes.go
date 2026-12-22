package scheduler

import "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"

// Fault codes of the scheduler service. They are fixed technical
// identifiers, uppercase letters, digits and single hyphens; the paired
// details are fixed technical strings that name the defect, never values.
const (
	codeInvalidSettings   = "SCHED-INVALID-SETTINGS"
	detailInvalidSettings = "the scheduler settings are not usable as given"

	codeNilStore      = "SCHED-NIL-STORE"
	detailNilStore    = "the scheduler needs a schedule store"
	codeNilDispatcher = "SCHED-NIL-DISPATCHER"
	detailNilDispatch = "the scheduler needs a dispatch target"
	codeNilLogger     = "SCHED-NIL-LOGGER"
	detailNilLogger   = "the scheduler needs a logger"
	codeNilMeter      = "SCHED-NIL-METER"
	detailNilMeter    = "the scheduler needs a meter"

	codeServiceUnwired   = "SCHED-SERVICE-UNWIRED"
	detailServiceUnwired = "the scheduler service operation is not wired yet"
)

// unwired is the temporary stand-in body for operations the service
// implementation fills in; it fails closed rather than guessing.
func unwired() error {
	return faults.New(faults.CategoryInternal, codeServiceUnwired, detailServiceUnwired)
}
