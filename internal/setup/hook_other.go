//go:build !windows

package setup

import (
	"aem/pkg/process"
	"os/exec"
)

// hookCommand runs command through the POSIX shell.
func hookCommand(command string) *exec.Cmd {
	return exec.CommandContext(process.Context(), "sh", "-c", command)
}
