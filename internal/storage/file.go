package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/fruitsforge/debpub/internal/logging"
)

var (
	// ErrAlreadyExists is returned when PutIfNotExist fails because the file is present.
	ErrAlreadyExists = errors.New("storage: object already exists")
	// ErrNotFound is returned when an object does not exist.
	ErrNotFound = errors.New("storage: object not found")
	// ErrReadOnlyBackend is returned when a write operation is attempted on a read-only storage backend.
	ErrReadOnlyBackend = errors.New("storage: backend is read-only")
	// ErrUnsupported is returned when a storage backend does not support an operation.
	ErrUnsupported = errors.New("storage: operation not supported")
)

// FileBackend implements StorageBackend for the local filesystem or mounted volumes.
type FileBackend struct {
	BaseDir string
}

// ctxReader wraps an io.Reader to abort reads promptly when ctx is cancelled.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// NewFileBackend creates a new FileBackend pointing to baseDir.
func NewFileBackend(baseDir string) (*FileBackend, error) {
	abs, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, fmt.Errorf("file storage: invalid base directory: %w", err)
	}
	if err := os.MkdirAll(abs, 0755); err != nil {
		return nil, fmt.Errorf("file storage: failed creating base directory: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return &FileBackend{BaseDir: abs}, nil
}

func isWithinBase(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func (f *FileBackend) canonicalBase() (string, error) {
	abs, err := filepath.Abs(f.BaseDir)
	if err != nil {
		return "", fmt.Errorf("file storage: invalid base directory: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("file storage: resolve base directory: %w", err)
	}
	return abs, nil
}

func (f *FileBackend) resolve(p string, allowRoot bool) (string, error) {
	if strings.ContainsRune(p, '\x00') {
		return "", fmt.Errorf("file storage: invalid path %q", p)
	}
	rel := filepath.Clean(filepath.FromSlash(strings.TrimPrefix(p, "/")))
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("file storage: path %q escapes base directory", p)
	}
	if !allowRoot && rel == "." {
		return "", fmt.Errorf("file storage: invalid object path %q", p)
	}

	canonBase, err := f.canonicalBase()
	if err != nil {
		return "", err
	}

	full := filepath.Join(canonBase, rel)
	if !isWithinBase(canonBase, full) {
		return "", fmt.Errorf("file storage: path %q escapes base directory", p)
	}

	// Verify that neither the target (including dangling symlinks) nor any existing
	// ancestor escapes canonBase through symlinks.
	if fi, err := os.Lstat(full); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			resolved, evalErr := filepath.EvalSymlinks(full)
			if evalErr != nil || !isWithinBase(canonBase, resolved) {
				return "", fmt.Errorf("file storage: symlink %q escapes base directory", p)
			}
		}
	}

	cur := full
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return "", fmt.Errorf("file storage: symlink in path %q cannot be resolved safely: %w", p, evalErr)
			}
			if !isWithinBase(canonBase, resolved) {
				return "", fmt.Errorf("file storage: path %q escapes base directory via symlink", p)
			}
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("file storage: inspect path %q: %w", p, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}

	return full, nil
}

// Get retrieves an object reader from local filesystem storage.
func (f *FileBackend) Get(ctx context.Context, path string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fullPath, err := f.resolve(path, false)
	if err != nil {
		return nil, err
	}
	logging.Trace(ctx, "file storage get", "path", path, "fullPath", fullPath)
	file, err := os.Open(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("file storage get: %w", err)
	}
	return file, nil
}

// Put writes an object to local filesystem storage atomically using a temporary file.
func (f *FileBackend) Put(ctx context.Context, path string, data io.Reader, size int64, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fullPath, err := f.resolve(path, false)
	if err != nil {
		return err
	}
	logging.Trace(ctx, "file storage put", "path", path, "fullPath", fullPath, "size", size)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0755); err != nil {
		return fmt.Errorf("file storage put mkdir: %w", err)
	}

	// Write to temp file then atomic rename
	tmpFile, err := os.CreateTemp(filepath.Dir(fullPath), ".debpub-tmp-*")
	if err != nil {
		return fmt.Errorf("file storage create temp: %w", err)
	}
	tmpName := tmpFile.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := io.Copy(tmpFile, ctxReader{ctx: ctx, r: data}); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("file storage copy: %w", err)
	}
	if err := tmpFile.Chmod(0644); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("file storage chmod temp: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("file storage sync temp: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("file storage close temp: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, fullPath); err != nil {
		return fmt.Errorf("file storage rename: %w", err)
	}
	return nil
}

// PutBytes is a convenience helper storing a raw byte slice.
func (f *FileBackend) PutBytes(ctx context.Context, path string, data []byte, contentType string) error {
	return f.Put(ctx, path, bytes.NewReader(data), int64(len(data)), contentType)
}

// Delete removes an object from storage.
func (f *FileBackend) Delete(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fullPath, err := f.resolve(path, false)
	if err != nil {
		return err
	}
	logging.Trace(ctx, "file storage delete", "path", path, "fullPath", fullPath)
	err = os.Remove(fullPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("file storage delete: %w", err)
	}
	return nil
}

// Exists checks if an object exists.
func (f *FileBackend) Exists(ctx context.Context, path string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	fullPath, err := f.resolve(path, false)
	if err != nil {
		return false, err
	}
	logging.Trace(ctx, "file storage exists", "path", path, "fullPath", fullPath)
	_, err = os.Stat(fullPath)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// Size returns the byte size of an object in local filesystem storage.
func (f *FileBackend) Size(ctx context.Context, path string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	fullPath, err := f.resolve(path, false)
	if err != nil {
		return 0, err
	}
	logging.Trace(ctx, "file storage size", "path", path, "fullPath", fullPath)
	info, err := os.Stat(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, ErrNotFound
		}
		return 0, fmt.Errorf("file storage size: %w", err)
	}
	return info.Size(), nil
}

// List returns relative object paths matching a prefix.
func (f *FileBackend) List(ctx context.Context, prefix string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	searchDir, err := f.resolve(prefix, true)
	if err != nil {
		return nil, err
	}
	canonBase, err := f.canonicalBase()
	if err != nil {
		return nil, err
	}
	logging.Trace(ctx, "file storage list", "prefix", prefix, "searchDir", searchDir)
	var matches []string

	// If searchDir doesn't exist, return empty
	if _, err := os.Stat(searchDir); errors.Is(err, os.ErrNotExist) {
		return matches, nil
	}

	err = filepath.Walk(searchDir, func(p string, info os.FileInfo, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if !info.IsDir() {
			rel, err := filepath.Rel(canonBase, p)
			if err != nil {
				return err
			}
			matches = append(matches, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("file storage list: %w", err)
	}
	return matches, nil
}

// PutIfNotExist stores data atomically if and only if the object does not already exist.
func (f *FileBackend) PutIfNotExist(ctx context.Context, path string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fullPath, err := f.resolve(path, false)
	if err != nil {
		return err
	}
	logging.Trace(ctx, "file storage put-if-not-exist", "path", path, "fullPath", fullPath, "size", len(data))
	dir := filepath.Dir(fullPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("file storage mkdir: %w", err)
	}

	// Write complete payload to a temporary file, then atomically link into place
	// so readers never observe a 0-byte or partially written file.
	tmpFile, err := os.CreateTemp(dir, ".debpub-excl-*")
	if err != nil {
		return fmt.Errorf("file storage create exclusive temp: %w", err)
	}
	tmpName := tmpFile.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("file storage write exclusive temp: %w", err)
	}
	if err := tmpFile.Chmod(0644); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("file storage chmod exclusive temp: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("file storage sync exclusive temp: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("file storage close exclusive temp: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Link(tmpName, fullPath); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrAlreadyExists
		}
		return fmt.Errorf("file storage link exclusive: %w", err)
	}
	return nil
}
