//go:build !windows

package filesystem

import (
	"fmt"
	"os"
)

// osSymlink is replaceable in tests to simulate link creation failures.
var osSymlink = os.Symlink

func isReplaceableLink(_ string, info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0
}

// replaceLink creates the new link at a temporary sibling path and renames it
// over link. rename(2) replaces the directory entry atomically and does not
// follow an existing link, so readers always see either the old or the new
// target and a failure leaves the old link untouched.
func replaceLink(link, target string, _ bool) error {
	tmp := tempLinkName(link)
	if err := osSymlink(target, tmp); err != nil {
		return fmt.Errorf("create temporary link: %w", err)
	}
	if err := os.Rename(tmp, link); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace link: %w", err)
	}
	return nil
}
