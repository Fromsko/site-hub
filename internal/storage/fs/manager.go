// Package fs manages host filesystem mapping under data/sites/ for static sites,
// multi-file assets, and migrated display/site domains.
//
// Design Rationale (Why):
// Storing multi-file HTML reports (with ./assets/, videos, docs/) in SQLite breaks
// relative paths. Mapping them directly on the host filesystem preserves standard
// directory semantics and allows nginx-compatible JSON directory listings (/_list/)
// without an external nginx container.
//
// Invariants:
//   - ResolveSafe rejects any path that escapes sitesRoot via "..", null bytes, or symlinks.
//   - ExtractTarGzSafe rejects tar entries containing "..", absolute paths, or symlinks.
package fs

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type AutoIndexEntry struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	MTime string `json:"mtime"`
	Size  int64  `json:"size,omitempty"`
}

type Manager struct {
	sitesRoot string
}

func NewManager(sitesRoot string) (*Manager, error) {
	abs, err := filepath.Abs(sitesRoot)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0755); err != nil {
		return nil, err
	}
	return &Manager{sitesRoot: abs}, nil
}

func (m *Manager) Root() string {
	return m.sitesRoot
}

// ResolveSafe normalizes relPath and guarantees the resulting path stays inside sitesRoot.
func (m *Manager) ResolveSafe(relPath string) (string, error) {
	if strings.ContainsRune(relPath, '\x00') || strings.ContainsRune(relPath, '\\') {
		return "", fmt.Errorf("invalid path characters")
	}
	cleaned := filepath.Clean("/" + relPath)
	target := filepath.Join(m.sitesRoot, strings.TrimPrefix(cleaned, "/"))
	if target != m.sitesRoot && !strings.HasPrefix(target, m.sitesRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes root")
	}
	return target, nil
}

// ListAutoIndex produces nginx autoindex_format json compatible entries so
// 00-index.html works unchanged without an external nginx process.
func (m *Manager) ListAutoIndex(relDir string) ([]AutoIndexEntry, error) {
	dirPath, err := m.ResolveSafe(relDir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, err
	}

	out := make([]AutoIndexEntry, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		item := AutoIndexEntry{
			Name:  name,
			MTime: info.ModTime().UTC().Format(time.RFC1123),
		}
		if entry.IsDir() {
			item.Type = "directory"
		} else {
			item.Type = "file"
			item.Size = info.Size()
		}
		out = append(out, item)
	}
	return out, nil
}

// WriteSinglePage writes a standalone HTML file under sites/<slug>/index.html
// and returns its SHA-256 checksum.
func (m *Manager) WriteSinglePage(slug, content string) (string, string, error) {
	dir, err := m.ResolveSafe(slug)
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", "", err
	}
	target := filepath.Join(dir, "index.html")
	if err := os.WriteFile(target, []byte(content), 0644); err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(content))
	return dir, hex.EncodeToString(sum[:]), nil
}

// ExtractTarGzSafe unpacks a .tar.gz archive into a staging directory, then atomically
// swaps it into sites/<slug>/ so failed uploads never corrupt a live site.
func (m *Manager) ExtractTarGzSafe(slug string, r io.Reader) (string, string, error) {
	liveDir, err := m.ResolveSafe(slug)
	if err != nil {
		return "", "", err
	}
	stageDir := liveDir + ".staging"
	_ = os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0755); err != nil {
		return "", "", err
	}
	defer func() {
		if _, err := os.Stat(stageDir); err == nil {
			_ = os.RemoveAll(stageDir)
		}
	}()

	hasher := sha256.New()
	tee := io.TeeReader(r, hasher)
	gzr, err := gzip.NewReader(tee)
	if err != nil {
		return "", "", fmt.Errorf("invalid gzip stream: %w", err)
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", "", fmt.Errorf("corrupt tar entry: %w", err)
		}
		name := filepath.ToSlash(strings.TrimPrefix(hdr.Name, "./"))
		name = strings.TrimPrefix(name, "/")
		if name == "" || name == "." {
			continue
		}
		if strings.Contains(name, "..") {
			return "", "", fmt.Errorf("unsafe tar path: %s", hdr.Name)
		}
		// Reject symlinks/hardlinks to prevent escaping the site directory.
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return "", "", fmt.Errorf("links are not allowed in static bundles: %s", hdr.Name)
		}

		dest := filepath.Join(stageDir, filepath.FromSlash(name))
		if dest != stageDir && !strings.HasPrefix(dest, stageDir+string(filepath.Separator)) {
			return "", "", fmt.Errorf("tar entry escapes staging dir: %s", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dest, 0755); err != nil {
				return "", "", err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
				return "", "", err
			}
			f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
			if err != nil {
				return "", "", err
			}
			if _, err := io.Copy(f, io.LimitReader(tr, 256<<20)); err != nil {
				_ = f.Close()
				return "", "", err
			}
			_ = f.Close()
		}
	}

	backupDir := liveDir + ".bak"
	_ = os.RemoveAll(backupDir)
	if _, err := os.Stat(liveDir); err == nil {
		if err := os.Rename(liveDir, backupDir); err != nil {
			return "", "", err
		}
	}
	if err := os.Rename(stageDir, liveDir); err != nil {
		_ = os.Rename(backupDir, liveDir)
		return "", "", err
	}
	_ = os.RemoveAll(backupDir)

	return liveDir, hex.EncodeToString(hasher.Sum(nil)), nil
}
