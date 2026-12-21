package repo

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/lock"
	"github.com/fruitsforge/debpub/internal/storage"
	"github.com/fruitsforge/debpub/internal/testutil"
)

type stubReindexSigner struct{}

func (s *stubReindexSigner) SignDetached(_ context.Context, data []byte) ([]byte, error) {
	return append([]byte("SIG:"), data...), nil
}

func (s *stubReindexSigner) SignClear(_ context.Context, data []byte) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA256\n\n")
	buf.Write(data)
	buf.WriteString("-----BEGIN PGP SIGNATURE-----\nSTUB\n-----END PGP SIGNATURE-----\n")
	return buf.Bytes(), nil
}

type stubReindexVerifier struct{}

func (v *stubReindexVerifier) VerifyDetached(_ context.Context, data, sig []byte) error {
	expected := append([]byte("SIG:"), data...)
	if !bytes.Equal(sig, expected) {
		return errors.New("detached signature mismatch")
	}
	return nil
}

func (v *stubReindexVerifier) VerifyClear(_ context.Context, signed []byte) error {
	if !bytes.Contains(signed, []byte("-----BEGIN PGP SIGNED MESSAGE-----")) || !bytes.Contains(signed, []byte("-----BEGIN PGP SIGNATURE-----")) {
		return errors.New("invalid clearsigned manifest")
	}
	return nil
}

func seedPoolPackage(t *testing.T, backend storage.StorageBackend, poolPath, pkg, version, arch string) {
	t.Helper()
	data := testutil.CreateTestDeb(t, testutil.DebOptions{
		Package:      pkg,
		Version:      version,
		Architecture: arch,
	})
	if err := backend.PutBytes(context.Background(), poolPath, data, "application/vnd.debian.binary-package"); err != nil {
		t.Fatalf("seedPoolPackage %s failed: %v", poolPath, err)
	}
}

func TestReindexerFromPoolAndValidate(t *testing.T) {
	ctx := context.Background()
	backend, err := storage.NewFileBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}

	// Seed pool/main/ with .deb, .udeb, .ddeb across multiple architectures and a non-deb file to ignore.
	seedPoolPackage(t, backend, "pool/main/a/app/app_1.0.0_amd64.deb", "app", "1.0.0", "amd64")
	seedPoolPackage(t, backend, "pool/main/a/app-installer/app-installer_1.0.0_arm64.udeb", "app-installer", "1.0.0", "arm64")
	seedPoolPackage(t, backend, "pool/main/a/app-dbgsym/app-dbgsym_1.0.0_all.ddeb", "app-dbgsym", "1.0.0", "all")
	if err := backend.PutBytes(ctx, "pool/main/README.txt", []byte("ignore me"), "text/plain"); err != nil {
		t.Fatalf("PutBytes README: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.Origin = "DebpubTest"
	cfg.Label = "DebpubTest"
	cfg.Sign = true
	cfg.LockEnabled = true

	reindexer := NewReindexer(cfg, backend, &stubReindexSigner{})
	res, err := reindexer.Reindex(ctx, ReindexOptions{})
	if err != nil {
		t.Fatalf("Reindex failed: %v", err)
	}

	if res.PackagesIndexed != 3 {
		t.Errorf("PackagesIndexed = %d, want 3", res.PackagesIndexed)
	}
	if !slices.Equal(res.Components, []string{"main"}) {
		t.Errorf("Components = %v, want [main]", res.Components)
	}
	if !slices.Equal(res.Architectures, []string{"all", "amd64", "arm64"}) {
		t.Errorf("Architectures = %v, want [all amd64 arm64]", res.Architectures)
	}

	// Verify all compressed variants exist for each detected architecture.
	for _, arch := range []string{"amd64", "arm64", "all"} {
		base := "dists/bookworm/main/binary-" + arch + "/Packages"
		for _, ext := range []string{"", ".gz", ".bz2", ".xz"} {
			exists, err := backend.Exists(ctx, base+ext)
			if err != nil || !exists {
				t.Errorf("expected %s to exist (exists=%v, err=%v)", base+ext, exists, err)
			}
		}
	}

	// Verify Release, Release.gpg, and InRelease exist.
	for _, p := range []string{"dists/bookworm/Release", "dists/bookworm/Release.gpg", "dists/bookworm/InRelease"} {
		exists, err := backend.Exists(ctx, p)
		if err != nil || !exists {
			t.Errorf("expected %s to exist (exists=%v, err=%v)", p, exists, err)
		}
	}

	// Verify distributed lock was released cleanly.
	lockExists, err := backend.Exists(ctx, "dists/bookworm/.lock")
	if err != nil || lockExists {
		t.Errorf("expected lock to be released (exists=%v, err=%v)", lockExists, err)
	}

	// Verify generated repository passes debpub validate (--deep + --verify-signature).
	validator := NewValidator(backend, &stubReindexVerifier{})
	report, err := validator.Validate(ctx, ValidateOptions{
		Codename:        "bookworm",
		Deep:            true,
		VerifySignature: true,
	})
	if err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	if !report.Valid {
		t.Errorf("expected report.Valid == true, issues: %+v", report.Issues)
	}
	if report.PackagesChecked != 3 {
		t.Errorf("PackagesChecked = %d, want 3", report.PackagesChecked)
	}
	if report.SignatureStatus != SignatureValid {
		t.Errorf("SignatureStatus = %q, want %q", report.SignatureStatus, SignatureValid)
	}
}

func TestReindexerPreserveVersions(t *testing.T) {
	tests := []struct {
		name             string
		preserveVersions bool
		wantVersions     []string
		unwantVersions   []string
	}{
		{
			name:             "preserve-versions false keeps latest Debian version",
			preserveVersions: false,
			wantVersions:     []string{"1.10.0"},
			unwantVersions:   []string{"1.2.0"},
		},
		{
			name:             "preserve-versions true keeps all versions",
			preserveVersions: true,
			wantVersions:     []string{"1.10.0", "1.2.0"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			backend, err := storage.NewFileBackend(t.TempDir())
			if err != nil {
				t.Fatalf("NewFileBackend: %v", err)
			}

			seedPoolPackage(t, backend, "pool/main/v/verpkg/verpkg_1.2.0_amd64.deb", "verpkg", "1.2.0", "amd64")
			seedPoolPackage(t, backend, "pool/main/v/verpkg/verpkg_1.10.0_amd64.deb", "verpkg", "1.10.0", "amd64")

			cfg := config.DefaultConfig()
			cfg.Codename = "bookworm"
			cfg.Component = "main"
			cfg.PreserveVersions = tt.preserveVersions
			cfg.LockEnabled = false

			reindexer := NewReindexer(cfg, backend, nil)
			if _, err := reindexer.Reindex(ctx, ReindexOptions{}); err != nil {
				t.Fatalf("Reindex failed: %v", err)
			}

			rc, err := backend.Get(ctx, "dists/bookworm/main/binary-amd64/Packages")
			if err != nil {
				t.Fatalf("Get Packages failed: %v", err)
			}
			raw, _ := io.ReadAll(rc)
			_ = rc.Close()

			content := string(raw)
			for _, v := range tt.wantVersions {
				if !strings.Contains(content, "Version: "+v) {
					t.Errorf("expected Packages to contain Version: %s, got:\n%s", v, content)
				}
			}
			for _, v := range tt.unwantVersions {
				if strings.Contains(content, "Version: "+v) {
					t.Errorf("expected Packages NOT to contain Version: %s, got:\n%s", v, content)
				}
			}
		})
	}
}

func TestReindexerComponentsScope(t *testing.T) {
	ctx := context.Background()

	t.Run("all-components indexes all components in pool", func(t *testing.T) {
		backend, err := storage.NewFileBackend(t.TempDir())
		if err != nil {
			t.Fatalf("NewFileBackend: %v", err)
		}

		seedPoolPackage(t, backend, "pool/main/m/main-pkg/main-pkg_1.0.0_amd64.deb", "main-pkg", "1.0.0", "amd64")
		seedPoolPackage(t, backend, "pool/contrib/c/contrib-pkg/contrib-pkg_2.0.0_arm64.deb", "contrib-pkg", "2.0.0", "arm64")

		cfg := config.DefaultConfig()
		cfg.Codename = "bookworm"
		cfg.Component = "main"
		cfg.LockEnabled = false

		reindexer := NewReindexer(cfg, backend, nil)
		res, err := reindexer.Reindex(ctx, ReindexOptions{AllComponents: true})
		if err != nil {
			t.Fatalf("Reindex --all-components failed: %v", err)
		}

		if !slices.Equal(res.Components, []string{"contrib", "main"}) {
			t.Errorf("Components = %v, want [contrib main]", res.Components)
		}

		report, err := NewValidator(backend, nil).Validate(ctx, ValidateOptions{Codename: "bookworm", Deep: true})
		if err != nil {
			t.Fatalf("Validate failed: %v", err)
		}
		if !report.Valid || report.PackagesChecked != 2 {
			t.Errorf("unexpected validation report: %+v", report)
		}
	})

	t.Run("single component preserves untouched components and drops stale architectures", func(t *testing.T) {
		backend, err := storage.NewFileBackend(t.TempDir())
		if err != nil {
			t.Fatalf("NewFileBackend: %v", err)
		}

		// First publish main (amd64 + i386) and contrib (arm64).
		seedPoolPackage(t, backend, "pool/main/m/main-pkg/main-pkg_1.0.0_amd64.deb", "main-pkg", "1.0.0", "amd64")
		seedPoolPackage(t, backend, "pool/main/m/old-pkg/old-pkg_1.0.0_i386.deb", "old-pkg", "1.0.0", "i386")
		seedPoolPackage(t, backend, "pool/contrib/c/contrib-pkg/contrib-pkg_2.0.0_arm64.deb", "contrib-pkg", "2.0.0", "arm64")

		cfg := config.DefaultConfig()
		cfg.Codename = "bookworm"
		cfg.Component = "main"
		cfg.LockEnabled = false

		reindexer := NewReindexer(cfg, backend, nil)
		if _, err := reindexer.Reindex(ctx, ReindexOptions{AllComponents: true}); err != nil {
			t.Fatalf("initial Reindex failed: %v", err)
		}

		// Delete the i386 .deb from pool/main/ and reindex only main.
		if err := backend.Delete(ctx, "pool/main/m/old-pkg/old-pkg_1.0.0_i386.deb"); err != nil {
			t.Fatalf("Delete old-pkg: %v", err)
		}

		if _, err := reindexer.Reindex(ctx, ReindexOptions{AllComponents: false}); err != nil {
			t.Fatalf("single-component Reindex failed: %v", err)
		}

		// Release should still contain contrib/binary-arm64/Packages, but NOT main/binary-i386/Packages.
		rc, err := backend.Get(ctx, "dists/bookworm/Release")
		if err != nil {
			t.Fatalf("Get Release: %v", err)
		}
		releaseRaw, _ := io.ReadAll(rc)
		_ = rc.Close()

		manifest, err := debian.ParseRelease(releaseRaw)
		if err != nil {
			t.Fatalf("ParseRelease: %v", err)
		}
		if !slices.Contains(manifest.Components, "contrib") || !slices.Contains(manifest.Components, "main") {
			t.Errorf("manifest.Components = %v, want both contrib and main", manifest.Components)
		}
		for _, idx := range manifest.Indices {
			if strings.HasPrefix(idx.Path, "main/binary-i386/") {
				t.Errorf("stale main/binary-i386 index should not appear in Release: %s", idx.Path)
			}
		}

		report, err := NewValidator(backend, nil).Validate(ctx, ValidateOptions{Codename: "bookworm", Deep: true})
		if err != nil {
			t.Fatalf("Validate failed: %v", err)
		}
		if !report.Valid || report.PackagesChecked != 2 {
			t.Errorf("unexpected validation report: %+v", report)
		}
	})
}

func TestReindexerDryRunDoesNotMutateStorage(t *testing.T) {
	ctx := context.Background()
	backend, err := storage.NewFileBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}

	seedPoolPackage(t, backend, "pool/main/d/dry-app/dry-app_1.0.0_amd64.deb", "dry-app", "1.0.0", "amd64")

	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.LockEnabled = true

	reindexer := NewReindexer(cfg, backend, nil)
	res, err := reindexer.Reindex(ctx, ReindexOptions{DryRun: true})
	if err != nil {
		t.Fatalf("Reindex DryRun failed: %v", err)
	}

	if !res.DryRun {
		t.Errorf("expected res.DryRun == true")
	}
	if len(res.Indices) != 1 || !strings.Contains(string(res.Indices[0].Content), "Package: dry-app") {
		t.Errorf("unexpected dry-run indices: %+v", res.Indices)
	}
	if !strings.Contains(string(res.Release), "Codename: bookworm") {
		t.Errorf("unexpected dry-run Release:\n%s", string(res.Release))
	}

	// Verify nothing was written under dists/.
	entries, err := backend.List(ctx, "dists")
	if err != nil {
		t.Fatalf("List dists: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("expected no files under dists/ in dry-run mode, found: %v", entries)
	}
}

func TestReindexerErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("missing codename", func(t *testing.T) {
		backend, err := storage.NewFileBackend(t.TempDir())
		if err != nil {
			t.Fatalf("NewFileBackend: %v", err)
		}
		cfg := config.DefaultConfig()
		cfg.Codename = ""

		_, err = NewReindexer(cfg, backend, nil).Reindex(ctx, ReindexOptions{})
		if err == nil {
			t.Fatal("expected error for missing codename, got nil")
		}
	})

	t.Run("empty pool returns ErrNoPoolPackages", func(t *testing.T) {
		backend, err := storage.NewFileBackend(t.TempDir())
		if err != nil {
			t.Fatalf("NewFileBackend: %v", err)
		}
		cfg := config.DefaultConfig()
		cfg.Codename = "bookworm"
		cfg.Component = "main"

		_, err = NewReindexer(cfg, backend, nil).Reindex(ctx, ReindexOptions{})
		if !errors.Is(err, ErrNoPoolPackages) {
			t.Fatalf("error = %v, want %v", err, ErrNoPoolPackages)
		}
	})

	t.Run("corrupt deb in pool returns error", func(t *testing.T) {
		backend, err := storage.NewFileBackend(t.TempDir())
		if err != nil {
			t.Fatalf("NewFileBackend: %v", err)
		}
		if err := backend.PutBytes(ctx, "pool/main/b/bad/bad_1.0.0_amd64.deb", []byte("not a valid ar archive"), "application/vnd.debian.binary-package"); err != nil {
			t.Fatalf("PutBytes: %v", err)
		}
		cfg := config.DefaultConfig()
		cfg.Codename = "bookworm"
		cfg.Component = "main"

		_, err = NewReindexer(cfg, backend, nil).Reindex(ctx, ReindexOptions{})
		if err == nil {
			t.Fatal("expected error for corrupt deb file, got nil")
		}
	})

	t.Run("lock contention fails cleanly", func(t *testing.T) {
		backend, err := storage.NewFileBackend(t.TempDir())
		if err != nil {
			t.Fatalf("NewFileBackend: %v", err)
		}
		seedPoolPackage(t, backend, "pool/main/l/lock-app/lock-app_1.0.0_amd64.deb", "lock-app", "1.0.0", "amd64")

		holder := lock.NewLocker(lock.LockerOptions{
			Backend:  backend,
			Codename: "bookworm",
			Timeout:  time.Second,
			TTL:      time.Minute,
			Reason:   "test-holder",
		})
		if err := holder.Acquire(ctx); err != nil {
			t.Fatalf("holder.Acquire: %v", err)
		}
		defer func() { _ = holder.Release(ctx) }()

		cfg := config.DefaultConfig()
		cfg.Codename = "bookworm"
		cfg.Component = "main"
		cfg.LockEnabled = true
		cfg.LockTimeout = 200 * time.Millisecond
		cfg.LockTTL = time.Minute

		_, err = NewReindexer(cfg, backend, nil).Reindex(ctx, ReindexOptions{})
		if err == nil {
			t.Fatal("expected lock acquisition error when lock is held, got nil")
		}
	})
}
