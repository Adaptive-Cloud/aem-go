//go:build windows

package setup

import (
	"aem/pkg/process"
	"os/exec"
	"syscall"
)

// hookCommand runs command through cmd.exe. The command line is passed
// verbatim: os/exec would otherwise quote the single argument with
// backslash escapes that cmd.exe does not understand, which breaks hooks
// containing quotes. With /S, cmd strips exactly the outer pair of quotes
// added here and runs the rest unchanged.
func hookCommand(command string) *exec.Cmd {
	cmd := exec.CommandContext(process.Context(), "cmd")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd /S /C "` + command + `"`}
	return cmd
}
