package mount

import (
	"errors"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func configureMountProcess(cmd *exec.Cmd, managed bool) {
	if managed {
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
		return
	}
	// rclone receives Ctrl+C through the shared Windows console.
	cmd.Cancel = nil
}

func mountStoppedCleanly(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && (uint32(exit.ExitCode()) == 0xC000013A || exit.ExitCode() == 130)
}
