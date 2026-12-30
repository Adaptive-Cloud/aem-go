//go:build windows

package filesystem

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func isReplaceableLink(path string, info os.FileInfo) bool {
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}

	// Go reports a directory junction as a directory rather than a symlink.
	// Its reparse-point attribute lets AEM replace the junction it creates when
	// symlink creation is unavailable, while ordinary files and directories
	// remain protected.
	pathPointer, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	attributes, err := windows.GetFileAttributes(pathPointer)
	return err == nil && attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// replaceLink switches link to target. Windows cannot rename a directory link
// over an existing one, so the replacement is created first at a temporary
// sibling path; only then is the old link removed and the new one renamed into
// place. If that final step fails, the link is recreated in place or the
// previous target is restored, so the path is never left without a link.
func replaceLink(link, target string, existing bool) error {
	tmp := tempLinkName(link)
	if err := createLinkOrJunction(tmp, target); err != nil {
		return err
	}

	previous, previousErr := "", error(nil)
	if existing {
		previous, previousErr = os.Readlink(link)
		if err := os.Remove(link); err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("remove existing link: %w", err)
		}
	}

	renameErr := os.Rename(tmp, link)
	if renameErr == nil {
		return nil
	}
	_ = os.Remove(tmp)
	if err := createLinkOrJunction(link, target); err == nil {
		return nil
	}
	if existing && previousErr == nil {
		if restoreErr := createLinkOrJunction(link, previous); restoreErr != nil {
			return fmt.Errorf("replace link: %w (restoring previous target %q also failed: %v)", renameErr, previous, restoreErr)
		}
	}
	return fmt.Errorf("replace link: %w", renameErr)
}

// createLinkOrJunction creates a directory symlink, falling back to a
// directory junction. Junctions do not require Developer Mode or an elevated
// shell and provide the same activation semantics for AEM's managed runtime
// directories when Windows refuses a symbolic link.
func createLinkOrJunction(link, target string) error {
	symlinkErr := os.Symlink(target, link)
	if symlinkErr == nil {
		return nil
	}
	if junctionErr := createWindowsJunction(link, target); junctionErr != nil {
		return fmt.Errorf("failed to create symlink or directory junction: symlink: %w; junction: %v", symlinkErr, junctionErr)
	}
	return nil
}

// createWindowsJunction creates a directory junction natively by writing a
// mount-point reparse point with FSCTL_SET_REPARSE_POINT. Unlike shelling out
// to "cmd /C mklink /J", no path is ever parsed by cmd.exe, so characters
// such as &, |, ^ or % in AEM_HOME or AEM_*_SYMLINK cannot change the command.
func createWindowsJunction(link, target string) (err error) {
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return fmt.Errorf("resolve junction target: %w", err)
	}
	buffer, err := encodeMountPointReparseBuffer(absTarget)
	if err != nil {
		return err
	}

	if err := os.Mkdir(link, 0o755); err != nil {
		return fmt.Errorf("create junction directory: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(link)
		}
	}()

	linkPointer, err := windows.UTF16PtrFromString(link)
	if err != nil {
		return fmt.Errorf("encode junction path: %w", err)
	}
	handle, err := windows.CreateFile(
		linkPointer,
		windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return fmt.Errorf("open junction directory: %w", err)
	}
	defer windows.CloseHandle(handle)

	var returned uint32
	if err := windows.DeviceIoControl(handle, windows.FSCTL_SET_REPARSE_POINT, &buffer[0], uint32(len(buffer)), nil, 0, &returned, nil); err != nil {
		return fmt.Errorf("set junction reparse point: %w", err)
	}
	return nil
}
