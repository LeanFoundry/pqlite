package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// DumpFile is one file of a dump. Size must equal the length of the content,
// because a tar header precedes the data.
type DumpFile struct {
	Name string
	Size int64
	Open func() (io.ReadCloser, error)
}

// BytesFile returns a DumpFile with in-memory content.
func BytesFile(name string, data []byte) DumpFile {
	return DumpFile{
		Name: name,
		Size: int64(len(data)),
		Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
	}
}

// PathFile returns a DumpFile that reads the file at p.
func PathFile(name, p string) (DumpFile, error) {
	st, err := os.Stat(p)
	if err != nil {
		return DumpFile{}, err
	}
	if !st.Mode().IsRegular() {
		return DumpFile{}, fmt.Errorf("backup: %s is not a regular file", p)
	}
	return DumpFile{
		Name: name,
		Size: st.Size(),
		Open: func() (io.ReadCloser, error) { return os.Open(p) },
	}, nil
}

// WriteDump writes a tar stream with the layout of a backup directory: the
// files under their names (application files under extra/), then
// manifest.json last.
func WriteDump(ctx context.Context, w io.Writer, m Manifest, files []DumpFile) error {
	tw := tar.NewWriter(w)
	seen := map[string]struct{}{}
	for _, f := range files {
		if err := validPutName(f.Name); err != nil {
			return err
		}
		if _, dup := seen[f.Name]; dup {
			return fmt.Errorf("backup: dump file %q listed twice", f.Name)
		}
		seen[f.Name] = struct{}{}
		if err := writeDumpFile(ctx, tw, m, f); err != nil {
			return err
		}
	}
	for _, mf := range m.Files {
		if _, ok := seen[mf.Name]; !ok {
			return fmt.Errorf("backup: manifest names %q, which is not in the dump", mf.Name)
		}
	}
	b, err := EncodeManifest(m)
	if err != nil {
		return err
	}
	if err := writeDumpFile(ctx, tw, m, BytesFile(ManifestName, b)); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("backup: write dump: %w", err)
	}
	return nil
}

func writeDumpFile(ctx context.Context, tw *tar.Writer, m Manifest, f DumpFile) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	hdr := &tar.Header{
		Typeflag: tar.TypeReg,
		Name:     f.Name,
		Mode:     fileMode,
		Size:     f.Size,
		ModTime:  m.CreatedAt,
		Format:   tar.FormatPAX,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("backup: write dump: %w", err)
	}
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("backup: open %s for the dump: %w", f.Name, err)
	}
	defer rc.Close()
	n, err := io.Copy(tw, ctxReader{ctx, rc})
	if err != nil {
		return fmt.Errorf("backup: write dump file %s: %w", f.Name, err)
	}
	if n != f.Size {
		return fmt.Errorf("backup: dump file %s has %d bytes, expected %d", f.Name, n, f.Size)
	}
	return nil
}

// ReadDump extracts a dump into dst and returns its manifest. Every file is
// written to a .tmp name and renamed; manifest.json is renamed last. Hashes
// are not checked here; see VerifyDir.
func ReadDump(ctx context.Context, r io.Reader, dst string) (Manifest, error) {
	if err := os.MkdirAll(dst, dirMode); err != nil {
		return Manifest{}, fmt.Errorf("backup: read dump: %w", err)
	}
	tr := tar.NewReader(r)
	var manifest []byte
	for {
		if err := ctx.Err(); err != nil {
			return Manifest{}, err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Manifest{}, fmt.Errorf("backup: read dump: %w", err)
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			return Manifest{}, fmt.Errorf("backup: dump entry %q is not a regular file", hdr.Name)
		}
		if err := validName(hdr.Name); err != nil {
			return Manifest{}, err
		}
		if hdr.Name == ManifestName {
			if manifest != nil {
				return Manifest{}, errors.New("backup: dump has two manifests")
			}
			manifest, err = io.ReadAll(io.LimitReader(tr, maxManifestSize+1))
			if err != nil {
				return Manifest{}, fmt.Errorf("backup: read dump manifest: %w", err)
			}
			if len(manifest) > maxManifestSize {
				return Manifest{}, errors.New("backup: dump manifest is too large")
			}
			continue
		}
		p := filepath.Join(dst, filepath.FromSlash(hdr.Name))
		if err := os.MkdirAll(filepath.Dir(p), dirMode); err != nil {
			return Manifest{}, fmt.Errorf("backup: read dump: %w", err)
		}
		if _, err := writeFileAtomic(ctx, p, tr); err != nil {
			return Manifest{}, fmt.Errorf("backup: extract %s: %w", hdr.Name, err)
		}
	}
	if manifest == nil {
		return Manifest{}, errors.New("backup: dump has no manifest")
	}
	m, err := DecodeManifest(manifest)
	if err != nil {
		return Manifest{}, err
	}
	for _, f := range m.Files {
		if err := validPutName(f.Name); err != nil {
			return Manifest{}, err
		}
	}
	if _, err := writeFileAtomic(ctx, filepath.Join(dst, ManifestName), bytes.NewReader(manifest)); err != nil {
		return Manifest{}, fmt.Errorf("backup: write manifest: %w", err)
	}
	return m, nil
}

const maxManifestSize = 16 << 20
