// Shared stdout formatting helpers for CLI commands (list, show, clean).
package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/repo"
)

func writePackageTable(w io.Writer, stanzas []*debian.PackageStanza) error {
	if len(stanzas) == 0 {
		_, err := fmt.Fprintln(w, "No packages found.")
		return err
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "PACKAGE\tVERSION\tARCHITECTURE\tSECTION\tSIZE"); err != nil {
		return err
	}

	for _, s := range stanzas {
		section := s.Section
		if section == "" {
			section = "-"
		}
		if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			s.Package,
			s.Version,
			s.Architecture,
			section,
			formatByteSize(s.Size),
		); err != nil {
			return err
		}
	}

	return tw.Flush()
}

func writeOrphanTable(w io.Writer, orphans []repo.OrphanFile) error {
	if len(orphans) == 0 {
		_, err := fmt.Fprintln(w, "No orphaned files found in pool/.")
		return err
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "PATH\tSIZE"); err != nil {
		return err
	}
	for _, orphan := range orphans {
		if _, err := fmt.Fprintf(tw, "%s\t%s\n", orphan.Path, formatByteSize(orphan.Size)); err != nil {
			return err
		}
	}
	return tw.Flush()
}

func writePackageStanzas(w io.Writer, stanzas []*debian.PackageStanza) error {
	for i, s := range stanzas {
		if i > 0 {
			if _, err := fmt.Fprintln(w); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(w, s.ToParagraph().String()); err != nil {
			return err
		}
	}
	return nil
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func formatByteSize(size int64) string {
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	div, exp := int64(unit), 0
	for n := size / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	if exp >= len(units) {
		exp = len(units) - 1
	}
	return fmt.Sprintf("%.1f %s", float64(size)/float64(div), units[exp])
}
