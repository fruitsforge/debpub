package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/fruitsforge/debpub/internal/logging"
)

const defaultSFTPDialTimeout = 30 * time.Second

// SFTPOptions holds connection settings for an SFTP remote repository.
type SFTPOptions struct {
	Host                  string
	Port                  int
	User                  string
	Password              string
	KeyPath               string
	BasePath              string
	KnownHostsPath        string
	InsecureIgnoreHostKey bool
	Timeout               time.Duration
}

// SFTPBackend implements StorageBackend over SSH/SFTP with atomic POSIX file operations.
type SFTPBackend struct {
	opts       SFTPOptions
	sshClient  *ssh.Client
	sftpClient *sftp.Client
}

// NewSFTPBackend establishes an SSH connection and initializes the SFTP subsystem.
func NewSFTPBackend(ctx context.Context, opts SFTPOptions) (*SFTPBackend, error) {
	if opts.Port == 0 {
		opts.Port = 22
	}
	dialTimeout := opts.Timeout
	if dialTimeout <= 0 {
		dialTimeout = defaultSFTPDialTimeout
	}

	var authMethods []ssh.AuthMethod
	if opts.KeyPath != "" {
		keyBytes, err := os.ReadFile(opts.KeyPath)
		if err != nil {
			return nil, fmt.Errorf("sftp: unable to read private key: %w", err)
		}
		signer, err := ssh.ParsePrivateKey(keyBytes)
		if err != nil {
			return nil, fmt.Errorf("sftp: unable to parse private key: %w", err)
		}
		authMethods = append(authMethods, ssh.PublicKeys(signer))
	}

	if opts.Password != "" {
		authMethods = append(authMethods, ssh.Password(opts.Password))
	}

	hostKeyCallback, err := buildHostKeyCallback(ctx, opts)
	if err != nil {
		return nil, err
	}

	sshConfig := &ssh.ClientConfig{
		User:            opts.User,
		Auth:            authMethods,
		HostKeyCallback: hostKeyCallback,
		Timeout:         dialTimeout,
	}

	addr := net.JoinHostPort(opts.Host, strconv.Itoa(opts.Port))
	slog.DebugContext(ctx, "Connecting to SFTP server",
		"addr", addr,
		"user", opts.User,
		"basePath", opts.BasePath,
		"authKey", opts.KeyPath != "",
		"authPassword", opts.Password != "",
		"insecureIgnoreHostKey", opts.InsecureIgnoreHostKey,
	)

	dialer := &net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("sftp: tcp dial error: %w", err)
	}
	handshakeDeadline := time.Now().Add(dialTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(handshakeDeadline) {
		handshakeDeadline = ctxDeadline
	}
	_ = conn.SetDeadline(handshakeDeadline)

	clientConn, chans, reqs, err := ssh.NewClientConn(conn, addr, sshConfig)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("sftp: ssh handshake error: %w", err)
	}
	sshClient := ssh.NewClient(clientConn, chans, reqs)

	sftpClient, err := sftp.NewClient(sshClient)
	if err != nil {
		_ = sshClient.Close()
		return nil, fmt.Errorf("sftp: client init error: %w", err)
	}
	_ = conn.SetDeadline(time.Time{})

	return &SFTPBackend{
		opts:       opts,
		sshClient:  sshClient,
		sftpClient: sftpClient,
	}, nil
}

func buildHostKeyCallback(ctx context.Context, opts SFTPOptions) (ssh.HostKeyCallback, error) {
	if opts.KnownHostsPath != "" {
		if opts.InsecureIgnoreHostKey {
			slog.DebugContext(ctx, "SFTP known_hosts takes precedence; omitting insecure host key ignore",
				"knownHostsPath", opts.KnownHostsPath)
		}
		cb, err := knownhosts.New(opts.KnownHostsPath)
		if err != nil {
			return nil, fmt.Errorf("sftp: load known_hosts %q: %w (specify --sftp-known-hosts or --sftp-insecure-ignore-host-key)", opts.KnownHostsPath, err)
		}
		return cb, nil
	}

	if opts.InsecureIgnoreHostKey {
		slog.WarnContext(ctx, "SFTP SSH host key verification is disabled (--sftp-insecure-ignore-host-key); connections are vulnerable to MITM attacks",
			"host", opts.Host, "port", opts.Port)
		return ssh.InsecureIgnoreHostKey(), nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("sftp: resolve home directory for known_hosts: %w (specify --sftp-known-hosts or --sftp-insecure-ignore-host-key)", err)
	}
	khPath := filepath.Join(home, ".ssh", "known_hosts")

	cb, err := knownhosts.New(khPath)
	if err != nil {
		return nil, fmt.Errorf("sftp: load known_hosts %q: %w (specify --sftp-known-hosts or --sftp-insecure-ignore-host-key)", khPath, err)
	}
	return cb, nil
}

// Close closes the underlying SFTP and SSH clients.
func (s *SFTPBackend) Close() error {
	var errs []string
	if err := s.sftpClient.Close(); err != nil {
		errs = append(errs, err.Error())
	}
	if err := s.sshClient.Close(); err != nil {
		errs = append(errs, err.Error())
	}
	if len(errs) > 0 {
		return fmt.Errorf("sftp close: %s", strings.Join(errs, "; "))
	}
	return nil
}

func (s *SFTPBackend) resolve(filePath string, allowRoot bool) (string, error) {
	if strings.ContainsAny(filePath, "\x00\\") {
		return "", fmt.Errorf("sftp storage: invalid path %q", filePath)
	}
	clean := path.Clean(strings.TrimPrefix(filePath, "/"))
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("sftp storage: path %q escapes base directory", filePath)
	}
	if !allowRoot && clean == "." {
		return "", fmt.Errorf("sftp storage: invalid object path %q", filePath)
	}
	base := path.Clean(s.opts.BasePath)
	if s.opts.BasePath == "" || base == "." {
		return clean, nil
	}
	if clean == "." {
		return base, nil
	}
	full := path.Join(base, clean)
	basePrefix := strings.TrimSuffix(base, "/") + "/"
	if full != base && !strings.HasPrefix(full, basePrefix) {
		return "", fmt.Errorf("sftp storage: path %q escapes base directory", filePath)
	}
	return full, nil
}

// Get retrieves an object reader from remote SFTP storage.
func (s *SFTPBackend) Get(ctx context.Context, filePath string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fullPath, err := s.resolve(filePath, false)
	if err != nil {
		return nil, err
	}
	logging.Trace(ctx, "sftp storage get", "path", filePath, "fullPath", fullPath)
	file, err := s.sftpClient.Open(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sftp get: %w", err)
	}
	return file, nil
}

// Put writes an object to remote SFTP storage atomically using a temporary file and POSIX rename.
func (s *SFTPBackend) Put(ctx context.Context, filePath string, data io.Reader, size int64, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fullPath, err := s.resolve(filePath, false)
	if err != nil {
		return err
	}
	logging.Trace(ctx, "sftp storage put", "path", filePath, "fullPath", fullPath, "size", size)
	dir := path.Dir(fullPath)
	if err := s.sftpClient.MkdirAll(dir); err != nil {
		return fmt.Errorf("sftp put mkdir: %w", err)
	}

	randBytes := make([]byte, 8)
	if _, err := rand.Read(randBytes); err != nil {
		return fmt.Errorf("sftp put rand: %w", err)
	}
	tmpPath := path.Join(dir, fmt.Sprintf(".debpub-tmp-%d-%x", os.Getpid(), randBytes))
	f, err := s.sftpClient.Create(tmpPath)
	if err != nil {
		return fmt.Errorf("sftp put create temp: %w", err)
	}

	if _, err := io.Copy(f, ctxReader{ctx: ctx, r: data}); err != nil {
		_ = f.Close()
		_ = s.sftpClient.Remove(tmpPath)
		return fmt.Errorf("sftp put copy: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = s.sftpClient.Remove(tmpPath)
		return fmt.Errorf("sftp put close temp: %w", err)
	}

	if err := ctx.Err(); err != nil {
		_ = s.sftpClient.Remove(tmpPath)
		return err
	}

	// Posix rename (atomic overwrite on OpenSSH and compatible servers)
	if err := s.sftpClient.PosixRename(tmpPath, fullPath); err != nil {
		var statusErr *sftp.StatusError
		if !errors.As(err, &statusErr) || statusErr.FxCode() != sftp.ErrSSHFxOpUnsupported {
			_ = s.sftpClient.Remove(tmpPath)
			return fmt.Errorf("sftp posix rename: %w", err)
		}
		// Fallback to SFTP v3 Rename only when posix-rename@openssh.com is unsupported.
		if errFallback := s.sftpClient.Rename(tmpPath, fullPath); errFallback != nil {
			if st, statErr := s.sftpClient.Stat(fullPath); statErr == nil && !st.IsDir() {
				if rmErr := s.sftpClient.Remove(fullPath); rmErr != nil {
					_ = s.sftpClient.Remove(tmpPath)
					return fmt.Errorf("sftp remove existing before rename: %w", rmErr)
				}
				if errRetry := s.sftpClient.Rename(tmpPath, fullPath); errRetry != nil {
					_ = s.sftpClient.Remove(tmpPath)
					return fmt.Errorf("sftp rename retry: %w", errRetry)
				}
			} else {
				_ = s.sftpClient.Remove(tmpPath)
				return fmt.Errorf("sftp rename: %w", errFallback)
			}
		}
	}

	return nil
}

// PutBytes is a convenience helper storing a raw byte slice on SFTP.
func (s *SFTPBackend) PutBytes(ctx context.Context, filePath string, data []byte, contentType string) error {
	return s.Put(ctx, filePath, bytes.NewReader(data), int64(len(data)), contentType)
}

// Delete removes an object from SFTP storage.
func (s *SFTPBackend) Delete(ctx context.Context, filePath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fullPath, err := s.resolve(filePath, false)
	if err != nil {
		return err
	}
	logging.Trace(ctx, "sftp storage delete", "path", filePath, "fullPath", fullPath)
	err = s.sftpClient.Remove(fullPath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("sftp delete: %w", err)
	}
	return nil
}

// Exists checks if an object exists on SFTP storage.
func (s *SFTPBackend) Exists(ctx context.Context, filePath string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	fullPath, err := s.resolve(filePath, false)
	if err != nil {
		return false, err
	}
	logging.Trace(ctx, "sftp storage exists", "path", filePath, "fullPath", fullPath)
	_, err = s.sftpClient.Stat(fullPath)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

// Size returns the byte size of an object on SFTP storage.
func (s *SFTPBackend) Size(ctx context.Context, filePath string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	fullPath, err := s.resolve(filePath, false)
	if err != nil {
		return 0, err
	}
	logging.Trace(ctx, "sftp storage size", "path", filePath, "fullPath", fullPath)
	info, err := s.sftpClient.Stat(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, ErrNotFound
		}
		return 0, fmt.Errorf("sftp size: %w", err)
	}
	return info.Size(), nil
}

// List returns relative object paths matching a prefix on SFTP storage.
func (s *SFTPBackend) List(ctx context.Context, prefix string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fullPrefix, err := s.resolve(prefix, true)
	if err != nil {
		return nil, err
	}
	logging.Trace(ctx, "sftp storage list", "prefix", prefix, "fullPrefix", fullPrefix)

	if _, err := s.sftpClient.Stat(fullPrefix); err != nil {
		if errors.Is(err, os.ErrNotExist) || os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("sftp list stat %s: %w", fullPrefix, err)
	}

	base := path.Clean(s.opts.BasePath)
	basePrefix := strings.TrimSuffix(base, "/") + "/"
	walker := s.sftpClient.Walk(fullPrefix)
	var paths []string

	for walker.Step() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := walker.Err(); err != nil {
			return nil, fmt.Errorf("sftp list walk %s: %w", walker.Path(), err)
		}
		if walker.Stat() == nil || walker.Stat().IsDir() {
			continue
		}
		p := path.Clean(walker.Path())
		if base != "" && base != "." {
			p = strings.TrimPrefix(p, basePrefix)
		}
		paths = append(paths, strings.TrimPrefix(p, "/"))
	}
	return paths, nil
}

// PutIfNotExist uses SFTP atomic exclusive create (os.O_CREATE | os.O_EXCL).
func (s *SFTPBackend) PutIfNotExist(ctx context.Context, filePath string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fullPath, err := s.resolve(filePath, false)
	if err != nil {
		return err
	}
	logging.Trace(ctx, "sftp storage put-if-not-exist", "path", filePath, "fullPath", fullPath, "size", len(data))
	dir := path.Dir(fullPath)
	if err := s.sftpClient.MkdirAll(dir); err != nil {
		return fmt.Errorf("sftp mkdir: %w", err)
	}

	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	f, err := s.sftpClient.OpenFile(fullPath, flags)
	if err != nil {
		if os.IsExist(err) {
			return ErrAlreadyExists
		}
		// Some SFTP servers (e.g. OpenSSH internal-sftp) return SSH_FX_FAILURE instead of SSH_FX_FILE_ALREADY_EXISTS on O_EXCL collision
		if _, statErr := s.sftpClient.Stat(fullPath); statErr == nil {
			return ErrAlreadyExists
		}
		return fmt.Errorf("sftp open exclusive: %w", err)
	}

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = s.sftpClient.Remove(fullPath)
		return fmt.Errorf("sftp write: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = s.sftpClient.Remove(fullPath)
		return fmt.Errorf("sftp close exclusive: %w", err)
	}
	return nil
}
