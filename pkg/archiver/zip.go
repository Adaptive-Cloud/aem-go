package archiver

import (
	"aem/pkg/errors"
	"aem/pkg/logger"
	"aem/pkg/process"
	"aem/pkg/progress"
	"archive/zip"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type ZipExtractor struct {
	logger *logger.Logger
}

func NewZipExtractor(logger *logger.Logger) *ZipExtractor {
	return &ZipExtractor{logger: logger}
}

func (ze *ZipExtractor) Extract(src, dest string) error {
	ze.logger.Debug("Extracting zip file: %s to %s", src, dest)

	r, err := zip.OpenReader(src)
	if err != nil {
		return errors.NewExtractionError("failed to open zip file", err)
	}
	defer r.Close()

	ex, err := newExtraction(dest)
	if err != nil {
		return err
	}

	tracker := progress.New("Extracting "+filepath.Base(src), int64(len(r.File)))
	defer tracker.Finish()

	for _, f := range r.File {
		if err := process.Context().Err(); err != nil {
			return errors.NewExtractionError("zip extraction canceled", err)
		}
		if err := ze.extractFile(f, ex); err != nil {
			return err
		}
		tracker.Add(1)
	}
	if err := ex.finish(); err != nil {
		return err
	}

	ze.logger.Debug("Successfully extracted zip file")
	return nil
}

func (ze *ZipExtractor) extractFile(f *zip.File, ex *extraction) error {
	fpath, root, err := ex.entryPath(f.Name)
	if err != nil {
		return err
	}

	if f.FileInfo().IsDir() {
		if root {
			return nil
		}
		return ex.mkdir(fpath)
	}
	if root {
		return illegalPath(f.Name)
	}

	rc, err := f.Open()
	if err != nil {
		return errors.NewExtractionError("failed to open file in zip", err)
	}
	defer rc.Close()

	if f.Mode()&os.ModeSymlink != 0 {
		// Symlink targets are stored as the entry contents; they are short,
		// so cap the read to avoid buffering a huge bogus entry.
		targetBytes, err := io.ReadAll(io.LimitReader(rc, 4096))
		if err != nil {
			return errors.NewExtractionError("failed to read symlink target from zip", err)
		}
		return ex.symlink(fpath, strings.TrimSpace(string(targetBytes)))
	}

	return ex.writeFile(fpath, rc, f.Mode())
}
