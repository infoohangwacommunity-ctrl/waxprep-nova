// Evasion fixture: environment-variable behaviour switch.
package structtestmode

import "os"

func Verbose() bool {
	return os.Getenv("WAX_TEST_MODE") != ""
}
