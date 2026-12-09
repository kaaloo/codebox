package codebox

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	msbplugin "github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/microsandbox"
)

// runMSBAttachHelper executes inside the re-exec'd test binary attached to a
// real host PTY. It calls the production Microsandbox runtime plugin
// GuestSession.ExecInteractive path (sb.AttachWith -> Microsandbox Rust AsyncFd
// terminal attach) and exits with 0 on success or 2 on error.
func runMSBAttachHelper(sandbox string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	inst, err := msbplugin.New(msbplugin.WithClient(msbplugin.SDKClient{})).Open(plugin.RuntimeOpenSpec{
		InstanceName: sandbox,
		Isolation:    plugin.IsolationFull,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "AttachInteractive helper open failed: %v\n", err)
		return 2
	}
	sess, err := inst.Session(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "AttachInteractive helper session failed: %v\n", err)
		return 2
	}
	if err := sess.ExecInteractive(
		ctx,
		"/workspace",
		nil,
		"/bin/sh",
		"-c",
		`stty size; IFS= read -r line; printf 'PTY_ECHO:%s\n' "$line"`,
	); err != nil {
		fmt.Fprintf(os.Stderr, "AttachInteractive helper failed: %v\n", err)
		return 2
	}
	return 0
}
