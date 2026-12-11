//go:build no_microsandbox

package codebox

import (
	"fmt"
	"os"
)

func runMSBAttachHelper(string) int {
	fmt.Fprintln(os.Stderr, ErrMicrosandboxNotCompiled)
	return 2
}
