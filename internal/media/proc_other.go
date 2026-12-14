//go:build !unix

package media

import (
	"os/exec"
	"time"
)

func isolate(cmd *exec.Cmd) {
	cmd.WaitDelay = 5 * time.Second
}
