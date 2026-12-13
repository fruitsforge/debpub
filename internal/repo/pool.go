// Shared Debian pool path computation, package inspection, and stanza sorting helpers.
// Keep shared internal/repo functions split into separate files by Debian domain concept
// (e.g., pool.go for pool/package helpers, index.go for Packages indices, release.go for Release manifests).

package repo

import (
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"debpub/internal/config"
	"debpub/internal/debian"
)

// computePoolPath generates the canonical Debian pool storage path:
// pool/<component>/<prefix>/<package>/<package>_<version>_<arch>.deb
// For packages beginning with "lib" (len > 3), prefix is the first 4 characters (e.g. "libf").
func computePoolPath(component string, pkg *debian.DebPackage) string {
	if component == "" {
		component = config.DefaultComponent
	}
	pkgName := pkg.Control.Package
	prefix := string(pkgName[0])
	if strings.HasPrefix(pkgName, "lib") && len(pkgName) > 3 {
		prefix = pkgName[:4]
	}

	filename := fmt.Sprintf("%s_%s_%s.deb", pkg.Control.Package, pkg.Control.Version, pkg.Control.Architecture)
	return path.Join("pool", component, prefix, pkgName, filename)
}

// inspectDebFile opens a local Debian binary package and parses its control metadata and checksums.
func inspectDebFile(filePath string) (*debian.DebPackage, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed opening deb %s: %w", filePath, err)
	}
	defer func() { _ = f.Close() }()

	pkg, err := debian.ParseDebReader(f)
	if err != nil {
		return nil, fmt.Errorf("failed parsing deb %s: %w", filePath, err)
	}
	return pkg, nil
}

// packageToStanza converts a parsed DebPackage and its repository-relative filename into a PackageStanza.
func packageToStanza(pkg *debian.DebPackage, filename string) *debian.PackageStanza {
	return &debian.PackageStanza{
		PackageControl: pkg.Control,
		Filename:       filename,
		Size:           pkg.Size,
		SHA256:         pkg.SHA256,
		SHA512:         pkg.SHA512,
		SHA1:           pkg.SHA1,
		MD5sum:         pkg.MD5,
	}
}

// sortStanzasAscending orders stanzas deterministically by Package, Architecture, and ascending Debian Version
// so that when multiple versions of the same package are merged in a batch, newer versions take precedence.
func sortStanzasAscending(stanzas []*debian.PackageStanza) {
	slices.SortFunc(stanzas, func(a, b *debian.PackageStanza) int {
		if a.Package != b.Package {
			return strings.Compare(a.Package, b.Package)
		}
		if a.Architecture != b.Architecture {
			return strings.Compare(a.Architecture, b.Architecture)
		}
		return debian.CompareVersions(a.Version, b.Version)
	})
}
