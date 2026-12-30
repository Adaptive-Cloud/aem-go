package archiver

import (
	"aem/pkg/errors"
	"aem/pkg/filesystem"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// maxSymlinkHops bounds symlink resolution so link cycles cannot hang
// extraction.
const maxSymlinkHops = 255

// extraction writes archive entries below dest and keeps every write inside
// it. Entry names must be local paths, writes never traverse a symlink below
// dest, and symlinks are created only after all other entries, once nothing
// else will be written, and are then verified to resolve inside dest.
type extraction struct {
	dest     string
	symlinks []pendingSymlink
	pending  map[string]int // link path -> index in symlinks
}

type pendingSymlink struct {
	path     string
	linkname string
}

func newExtraction(dest string) (*extraction, error) {
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return nil, errors.NewExtractionError("failed to resolve destination directory", err)
	}
	if err := os.MkdirAll(absDest, 0o755); err != nil {
		return nil, errors.NewExtractionError("failed to create destination directory", err)
	}
	return &extraction{dest: absDest, pending: map[string]int{}}, nil
}

// entryPath validates an archive member name and returns its path below dest.
// root reports a name that refers to dest itself, such as "./".
func (e *extraction) entryPath(name string) (path string, root bool, err error) {
	if name == "" || !isRelativeName(name) {
		return "", false, illegalPath(name)
	}
	if filepath.Clean(filepath.FromSlash(name)) == "." {
		return e.dest, true, nil
	}
	path, err = filesystem.SafeJoin(e.dest, filepath.FromSlash(name))
	if err != nil {
		return "", false, illegalPath(name)
	}
	return path, false, nil
}

func illegalPath(name string) error {
	return errors.NewExtractionError("illegal file path detected in archive", fmt.Errorf("entry: %q", name))
}

func isRelativeName(name string) bool {
	return !filepath.IsAbs(name) && filepath.VolumeName(name) == "" &&
		!strings.HasPrefix(name, "/") && !strings.HasPrefix(name, `\`)
}

// prepareParent creates the parent directories of path, refusing to traverse
// any existing symlink or other non-directory below dest.
func (e *extraction) prepareParent(path string) error {
	parent := filepath.Dir(path)
	if err := e.checkNoLinks(parent); err != nil {
		return err
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return errors.NewExtractionError("failed to create directory from archive", err)
	}
	return nil
}

// checkNoLinks verifies that every existing component of dir below dest is a
// real directory.
func (e *extraction) checkNoLinks(dir string) error {
	rel, err := filepath.Rel(e.dest, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return illegalPath(dir)
	}
	if rel == "." {
		return nil
	}
	current := e.dest
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return errors.NewExtractionError("failed to inspect extracted path", err)
		}
		if !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return errors.NewExtractionError("archive entry would be written through a symlink or file", fmt.Errorf("path: %s", current))
		}
	}
	return nil
}

// clearPath removes whatever currently exists at path (a later archive entry
// replaces an earlier one). path's parents have been verified, so RemoveAll
// cannot leave dest; it removes a symlink itself rather than its target.
func (e *extraction) clearPath(path string) error {
	e.dropPending(path)
	if err := os.RemoveAll(path); err != nil {
		return errors.NewExtractionError("failed to remove existing extracted path", err)
	}
	return nil
}

// dropPending forgets a recorded symlink at path because a later archive
// entry replaces it.
func (e *extraction) dropPending(path string) {
	if idx, ok := e.pending[path]; ok {
		e.symlinks[idx].path = ""
		delete(e.pending, path)
	}
}

func (e *extraction) mkdir(path string) error {
	if err := e.prepareParent(path); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.IsDir() && info.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0 {
			return nil
		}
		if err := e.clearPath(path); err != nil {
			return err
		}
	}
	e.dropPending(path)
	// Directory modes from the archive are ignored: a restrictive mode such
	// as 0500 would block writing the directory's own entries.
	if err := os.Mkdir(path, 0o755); err != nil && !os.IsExist(err) {
		return errors.NewExtractionError("failed to create directory from archive", err)
	}
	return nil
}

// fileMode keeps the permission and executable bits of an archive mode while
// dropping setuid, setgid, sticky and group/world write bits, and always
// leaves the file readable and writable by its owner.
func fileMode(mode os.FileMode) os.FileMode {
	return mode.Perm()&0o755 | 0o600
}

func (e *extraction) writeFile(path string, r io.Reader, mode os.FileMode) error {
	if err := e.prepareParent(path); err != nil {
		return err
	}
	if err := e.clearPath(path); err != nil {
		return err
	}
	perm := fileMode(mode)
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return errors.NewExtractionError("failed to create file from archive", err)
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		return errors.NewExtractionError("failed to write file from archive", err)
	}
	if err := out.Close(); err != nil {
		return errors.NewExtractionError("failed to close extracted file", err)
	}
	// OpenFile applies the umask; Chmod sets the masked archive mode exactly.
	if err := os.Chmod(path, perm); err != nil {
		return errors.NewExtractionError("failed to apply extracted file permissions", err)
	}
	return nil
}

// hardlink creates path as a hard link to the earlier archive member
// linkname, which is named relative to the archive root. If the file system
// does not support hard links, the contents are copied instead.
func (e *extraction) hardlink(path, linkname string) error {
	source, root, err := e.entryPath(linkname)
	if err != nil || root {
		return errors.NewExtractionError("illegal hard link target in archive", fmt.Errorf("%s -> %q", path, linkname))
	}
	if source == path {
		return nil
	}
	if idx, ok := e.pending[source]; ok {
		// The source is a symlink that has not been created yet; link to
		// the same location it points at.
		target := filepath.Join(filepath.Dir(source), filepath.FromSlash(e.symlinks[idx].linkname))
		rel, err := filepath.Rel(filepath.Dir(path), target)
		if err != nil {
			return errors.NewExtractionError("illegal hard link target in archive", err)
		}
		return e.symlink(path, filepath.ToSlash(rel))
	}
	if err := e.checkNoLinks(filepath.Dir(source)); err != nil {
		return err
	}
	info, err := os.Lstat(source)
	if err != nil {
		return errors.NewExtractionError("hard link target is missing from archive", fmt.Errorf("%s -> %q: %w", path, linkname, err))
	}
	if !info.Mode().IsRegular() {
		return errors.NewExtractionError("hard link target is not a regular file", fmt.Errorf("%s -> %q", path, linkname))
	}
	if err := e.prepareParent(path); err != nil {
		return err
	}
	if err := e.clearPath(path); err != nil {
		return err
	}
	if err := os.Link(source, path); err == nil {
		return nil
	}
	in, err := os.Open(source)
	if err != nil {
		return errors.NewExtractionError("failed to open hard link target", err)
	}
	defer in.Close()
	return e.writeFile(path, in, info.Mode())
}

// symlink records a symlink to create once all other entries are written.
// Absolute targets and targets that lexically leave dest are rejected now;
// the resolved location is verified again after creation.
func (e *extraction) symlink(path, linkname string) error {
	if linkname == "" {
		return errors.NewExtractionError("empty symlink target in archive", fmt.Errorf("path: %s", path))
	}
	if !isRelativeName(linkname) {
		return errors.NewExtractionError("absolute symlink target in archive", fmt.Errorf("%s -> %q", path, linkname))
	}
	if !e.within(filepath.Join(filepath.Dir(path), filepath.FromSlash(linkname))) {
		return errors.NewExtractionError("symlink target escapes extraction directory", fmt.Errorf("%s -> %q", path, linkname))
	}
	e.dropPending(path)
	e.pending[path] = len(e.symlinks)
	e.symlinks = append(e.symlinks, pendingSymlink{path: path, linkname: linkname})
	return nil
}

func (e *extraction) within(path string) bool {
	rel, err := filepath.Rel(e.dest, filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// finish creates the recorded symlinks and verifies that each resolves inside
// dest given the final state of the tree, which also catches chains of links
// whose individual targets looked local.
func (e *extraction) finish() error {
	var created []string
	fail := func(err error) error {
		for _, link := range created {
			_ = os.Remove(link)
		}
		return err
	}
	for _, link := range e.symlinks {
		if link.path == "" {
			continue
		}
		if err := e.prepareParent(link.path); err != nil {
			return fail(err)
		}
		if info, err := os.Lstat(link.path); err == nil {
			if info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
				if err := os.Remove(link.path); err != nil {
					return fail(errors.NewExtractionError("archive symlink would replace a non-empty directory", fmt.Errorf("path: %s", link.path)))
				}
			} else if err := os.Remove(link.path); err != nil {
				return fail(errors.NewExtractionError("failed to remove existing extracted path", err))
			}
		}
		if err := os.Symlink(link.linkname, link.path); err != nil {
			return fail(errors.NewExtractionError("failed to create symlink from archive", err))
		}
		created = append(created, link.path)
	}

	resolvedDest, err := resolvePath(e.dest)
	if err != nil {
		return fail(errors.NewExtractionError("failed to resolve extraction directory", err))
	}
	for _, link := range created {
		resolved, err := resolvePath(link)
		if err != nil {
			return fail(errors.NewExtractionError("failed to resolve symlink from archive", fmt.Errorf("%s: %w", link, err)))
		}
		rel, err := filepath.Rel(resolvedDest, resolved)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return fail(errors.NewExtractionError("symlink target escapes extraction directory", fmt.Errorf("%s resolves to %s", link, resolved)))
		}
	}
	return nil
}

// resolvePath resolves symlinks in the absolute path p like
// filepath.EvalSymlinks, but tolerates missing components, which are
// resolved lexically. It therefore also gives the location a dangling link
// would write to.
func resolvePath(p string) (string, error) {
	// p is deliberately not cleaned: "link/.." must step out of the link's
	// target, not cancel the link component lexically.
	volume := filepath.VolumeName(p)
	root := volume + string(filepath.Separator)
	resolved := root
	pending := splitPath(p[len(volume):])
	hops := 0
	missing := false
	for len(pending) > 0 {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, part)
		if missing {
			resolved = next
			continue
		}
		info, err := os.Lstat(next)
		if os.IsNotExist(err) {
			missing = true
			resolved = next
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			resolved = next
			continue
		}
		hops++
		if hops > maxSymlinkHops {
			return "", fmt.Errorf("too many levels of symbolic links: %s", p)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(target) {
			targetVolume := filepath.VolumeName(target)
			resolved = targetVolume + string(filepath.Separator)
			target = target[len(targetVolume):]
		}
		pending = append(splitPath(target), pending...)
	}
	return resolved, nil
}

func splitPath(p string) []string {
	return strings.Split(filepath.ToSlash(p), "/")
}
