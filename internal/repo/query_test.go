package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/storage"
	"github.com/fruitsforge/debpub/internal/testutil"
)

func seedQueryTestRepo(t *testing.T) storage.StorageBackend {
	t.Helper()

	repoDir := t.TempDir()
	incomingDir := t.TempDir()
	backend, err := storage.NewFileBackend(repoDir)
	if err != nil {
		t.Fatalf("failed creating FileBackend: %v", err)
	}

	writeDeb := func(opts testutil.DebOptions) string {
		t.Helper()
		data := testutil.CreateTestDeb(t, opts)
		p := filepath.Join(incomingDir, opts.Package+"_"+opts.Version+"_"+opts.Architecture+".deb")
		if err := os.WriteFile(p, data, 0644); err != nil {
			t.Fatalf("failed writing test deb %s: %v", p, err)
		}
		return p
	}

	ctx := context.Background()

	// Publish into bookworm/main with PreserveVersions=true
	mainCfg := config.DefaultConfig()
	mainCfg.Codename = "bookworm"
	mainCfg.Component = "main"
	mainCfg.PreserveVersions = true
	mainPub := NewPublisher(mainCfg, backend, nil)

	mainDebs := []string{
		writeDeb(testutil.DebOptions{
			Package:      "alpha-cli",
			Version:      "1.2.0",
			Architecture: "amd64",
			Maintainer:   "Alice <alice@example.com>",
			Description:  "Alpha CLI tool v1.2.0",
			CustomFields: map[string]string{
				"Section":  "utils",
				"Depends":  "libc6 (>= 2.31)",
				"Homepage": "https://example.com/alpha",
			},
		}),
		writeDeb(testutil.DebOptions{
			Package:      "alpha-cli",
			Version:      "1.10.0",
			Architecture: "amd64",
			Maintainer:   "Alice <alice@example.com>",
			Description:  "Alpha CLI tool v1.10.0",
			CustomFields: map[string]string{
				"Section":  "utils",
				"Depends":  "libc6 (>= 2.36)",
				"Homepage": "https://example.com/alpha",
			},
		}),
		writeDeb(testutil.DebOptions{
			Package:      "alpha-cli",
			Version:      "1.10.0",
			Architecture: "arm64",
			Maintainer:   "Alice <alice@example.com>",
			Description:  "Alpha CLI tool v1.10.0",
			CustomFields: map[string]string{
				"Section":  "utils",
				"Depends":  "libc6 (>= 2.36)",
				"Homepage": "https://example.com/alpha",
			},
		}),
		writeDeb(testutil.DebOptions{
			Package:      "libbeta-dev",
			Version:      "2.0.0",
			Architecture: "amd64",
			Description:  "Beta development headers",
			CustomFields: map[string]string{
				"Section": "libdevel",
			},
		}),
		writeDeb(testutil.DebOptions{
			Package:      "g++",
			Version:      "12.2.0",
			Architecture: "amd64",
			Description:  "GNU C++ compiler",
			CustomFields: map[string]string{
				"Section": "devel",
			},
		}),
		writeDeb(testutil.DebOptions{
			Package:      "docs-common",
			Version:      "1.0.0",
			Architecture: "all",
			Description:  "Shared documentation",
			CustomFields: map[string]string{
				"Section": "doc",
			},
		}),
	}

	if err := mainPub.PublishDebFiles(ctx, mainDebs); err != nil {
		t.Fatalf("PublishDebFiles(main) failed: %v", err)
	}

	// Publish into bookworm/contrib
	contribCfg := config.DefaultConfig()
	contribCfg.Codename = "bookworm"
	contribCfg.Component = "contrib"
	contribPub := NewPublisher(contribCfg, backend, nil)

	contribDeb := writeDeb(testutil.DebOptions{
		Package:      "extra-plugin",
		Version:      "0.5.0",
		Architecture: "amd64",
		Description:  "Contrib plugin",
		CustomFields: map[string]string{
			"Section": "contrib/misc",
		},
	})
	if err := contribPub.PublishDebFiles(ctx, []string{contribDeb}); err != nil {
		t.Fatalf("PublishDebFiles(contrib) failed: %v", err)
	}

	return backend
}

func TestQuerierListPackages(t *testing.T) {
	backend := seedQueryTestRepo(t)
	querier := NewQuerier(backend)
	ctx := context.Background()

	tests := []struct {
		name      string
		opts      ListOptions
		wantCount int
		wantFirst string // "pkg@ver/arch"
		wantErr   bool
	}{
		{
			name: "all packages in bookworm/main sorted deterministically",
			opts: ListOptions{
				Codename:  "bookworm",
				Component: "main",
			},
			wantCount: 6,
			wantFirst: "alpha-cli@1.10.0/amd64",
		},
		{
			name: "defaults component to main when empty",
			opts: ListOptions{
				Codename: "bookworm",
			},
			wantCount: 6,
			wantFirst: "alpha-cli@1.10.0/amd64",
		},
		{
			name: "filter by architecture arm64",
			opts: ListOptions{
				Codename:     "bookworm",
				Component:    "main",
				Architecture: "arm64",
			},
			wantCount: 1,
			wantFirst: "alpha-cli@1.10.0/arm64",
		},
		{
			name: "filter by component contrib",
			opts: ListOptions{
				Codename:  "bookworm",
				Component: "contrib",
			},
			wantCount: 1,
			wantFirst: "extra-plugin@0.5.0/amd64",
		},
		{
			name: "glob pattern lib*",
			opts: ListOptions{
				Codename:  "bookworm",
				Component: "main",
				Pattern:   "lib*",
			},
			wantCount: 1,
			wantFirst: "libbeta-dev@2.0.0/amd64",
		},
		{
			name: "regex pattern ^alpha-.*|docs-common$",
			opts: ListOptions{
				Codename:  "bookworm",
				Component: "main",
				Pattern:   "^alpha-.*|docs-common$",
			},
			wantCount: 4,
			wantFirst: "alpha-cli@1.10.0/amd64",
		},
		{
			name: "literal package name containing plus signs g++",
			opts: ListOptions{
				Codename:  "bookworm",
				Component: "main",
				Pattern:   "g++",
			},
			wantCount: 1,
			wantFirst: "g++@12.2.0/amd64",
		},
		{
			name: "non-existent arch returns empty slice without error",
			opts: ListOptions{
				Codename:     "bookworm",
				Component:    "main",
				Architecture: "riscv64",
			},
			wantCount: 0,
		},
		{
			name: "missing codename returns error",
			opts: ListOptions{
				Component: "main",
			},
			wantErr: true,
		},
		{
			name: "invalid glob pattern returns error",
			opts: ListOptions{
				Codename: "bookworm",
				Pattern:  "[unclosed",
			},
			wantErr: true,
		},
		{
			name: "invalid regex pattern returns error",
			opts: ListOptions{
				Codename: "bookworm",
				Pattern:  "(unclosed",
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := querier.ListPackages(ctx, tt.opts)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ListPackages() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if len(got) != tt.wantCount {
				t.Fatalf("len(ListPackages()) = %d, want %d", len(got), tt.wantCount)
			}
			if tt.wantFirst != "" {
				first := got[0].Package + "@" + got[0].Version + "/" + got[0].Architecture
				if first != tt.wantFirst {
					t.Errorf("first package = %q, want %q", first, tt.wantFirst)
				}
			}
		})
	}
}

func TestQuerierShowPackage(t *testing.T) {
	backend := seedQueryTestRepo(t)
	querier := NewQuerier(backend)
	ctx := context.Background()

	tests := []struct {
		name        string
		opts        ShowOptions
		wantCount   int
		wantVersion string
		wantErr     error
	}{
		{
			name: "latest version across all architectures",
			opts: ShowOptions{
				Codename:  "bookworm",
				Component: "main",
				Package:   "alpha-cli",
			},
			wantCount:   2,
			wantVersion: "1.10.0",
		},
		{
			name: "latest version filtered by arch",
			opts: ShowOptions{
				Codename:     "bookworm",
				Component:    "main",
				Package:      "alpha-cli",
				Architecture: "amd64",
			},
			wantCount:   1,
			wantVersion: "1.10.0",
		},
		{
			name: "explicit older version",
			opts: ShowOptions{
				Codename:  "bookworm",
				Component: "main",
				Package:   "alpha-cli",
				Version:   "1.2.0",
			},
			wantCount:   1,
			wantVersion: "1.2.0",
		},
		{
			name: "package not found",
			opts: ShowOptions{
				Codename:  "bookworm",
				Component: "main",
				Package:   "nonexistent",
			},
			wantErr: ErrPackageNotFound,
		},
		{
			name: "version not found",
			opts: ShowOptions{
				Codename:  "bookworm",
				Component: "main",
				Package:   "alpha-cli",
				Version:   "9.9.9",
			},
			wantErr: ErrPackageNotFound,
		},
		{
			name: "arch not found",
			opts: ShowOptions{
				Codename:     "bookworm",
				Component:    "main",
				Package:      "alpha-cli",
				Architecture: "s390x",
			},
			wantErr: ErrPackageNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := querier.ShowPackage(ctx, tt.opts)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("ShowPackage() error = %v, want errors.Is(_, %v)", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ShowPackage() unexpected error: %v", err)
			}
			if len(got) != tt.wantCount {
				t.Fatalf("len(ShowPackage()) = %d, want %d", len(got), tt.wantCount)
			}
			if got[0].Version != tt.wantVersion {
				t.Errorf("got[0].Version = %q, want %q", got[0].Version, tt.wantVersion)
			}
		})
	}
}
