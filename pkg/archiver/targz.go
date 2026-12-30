package archiver

import (
	"aem/pkg/errors"
	"aem/pkg/logger"
	"aem/pkg/process"
	"aem/pkg/progress"
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
)

type TarGzExtractor struct {
	logger *logger.Logger
}

func NewTarGzExtractor(logger *logger.Logger) *TarGzExtractor {
	return &TarGzExtractor{logger: logger}
}

func (te *TarGzExtractor) Extract(src, dest string) error {
	te.logger.Debug("Extracting tar.gz file: %s to %s", src, dest)

	totalEntries, err := te.countEntries(src)
	if err != nil {
		return err
	}

	file, err := os.Open(src)
	if err != nil {
		return errors.NewExtractionError("failed to open tar.gz file", err)
	}
	defer file.Close()

	gzr, err := gzip.NewReader(file)
	if err != nil {
		return errors.NewExtractionError("failed to create gzip reader", err)
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	ex, err := newExtraction(dest)
	if err != nil {
		return err
	}

	tracker := progress.New("Extracting "+filepath.Base(src), totalEntries)
	defer tracker.Finish()

	for {
		if err := process.Context().Err(); err != nil {
			return errors.NewExtractionError("tar.gz extraction canceled", err)
		}

		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return errors.NewExtractionError("failed reading tar entry", err)
		}

		if header.Typeflag == tar.TypeXGlobalHeader {
			tracker.Add(1)
			continue
		}

		target, root, err := ex.entryPath(header.Name)
		if err != nil {
			return err
		}

		switch header.Typeflag {
		case tar.TypeDir:
			if !root {
				if err := ex.mkdir(target); err != nil {
					return err
				}
			}
		case tar.TypeReg, tar.TypeCont, tar.TypeGNUSparse:
			if root {
				return illegalPath(header.Name)
			}
			if err := ex.writeFile(target, tr, header.FileInfo().Mode()); err != nil {
				return err
			}
		case tar.TypeLink:
			if root {
				return illegalPath(header.Name)
			}
			if err := ex.hardlink(target, header.Linkname); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if root {
				return illegalPath(header.Name)
			}
			if err := ex.symlink(target, header.Linkname); err != nil {
				return err
			}
		default:
			// Device nodes, FIFOs and vendor-specific entries are never part
			// of a runtime distribution and are not created.
			te.logger.Info("Skipping unsupported tar entry %q (type %q)", header.Name, string(rune(header.Typeflag)))
		}

		tracker.Add(1)
	}

	return ex.finish()
}

func (te *TarGzExtractor) countEntries(src string) (int64, error) {
	file, err := os.Open(src)
	if err != nil {
		return 0, errors.NewExtractionError("failed to open tar.gz file for counting", err)
	}
	defer file.Close()

	gzr, err := gzip.NewReader(file)
	if err != nil {
		return 0, errors.NewExtractionError("failed to create gzip reader for counting", err)
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	var count int64
	for {
		if err := process.Context().Err(); err != nil {
			return 0, errors.NewExtractionError("tar.gz entry count canceled", err)
		}
		_, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, errors.NewExtractionError("failed reading tar entry count", err)
		}
		count++
	}

	return count, nil
}
