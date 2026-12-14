//go:build unix

package media

import (
	"os/exec"
	"syscall"
	"time"
)

// isolate puts cmd in its own process group and makes cancellation kill the
// whole group. yt-dlp spawns ffmpeg; killing only the parent would leave that
// child running.
func isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 5 * time.Second
}
