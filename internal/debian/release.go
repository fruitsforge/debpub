package debian

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// GenerateRelease builds the Release file string content from metadata and index checksums.
func GenerateRelease(m *ReleaseManifest) []byte {
	var buf bytes.Buffer
	writef := func(format string, a ...any) {
		_, _ = fmt.Fprintf(&buf, format, a...)
	}

	if m.Origin != "" {
		writef("Origin: %s\n", m.Origin)
	}
	if m.Label != "" {
		writef("Label: %s\n", m.Label)
	}
	if m.Suite != "" {
		writef("Suite: %s\n", m.Suite)
	}
	writef("Codename: %s\n", m.Codename)

	dateStr := m.Date
	if dateStr == "" {
		dateStr = time.Now().UTC().Format(time.RFC1123)
	}
	writef("Date: %s\n", dateStr)

	if m.ValidUntil != "" {
		writef("Valid-Until: %s\n", m.ValidUntil)
	}

	if len(m.Architectures) > 0 {
		archs := dedupeStrings(m.Architectures)
		slices.Sort(archs)
		writef("Architectures: %s\n", strings.Join(archs, " "))
	}

	if len(m.Components) > 0 {
		comps := dedupeStrings(m.Components)
		slices.Sort(comps)
		writef("Components: %s\n", strings.Join(comps, " "))
	}

	if m.Description != "" {
		writef("Description: %s\n", m.Description)
	}

	// Sort indices deterministically by relative path
	slices.SortFunc(m.Indices, func(a, b IndexChecksum) int {
		return cmp.Compare(a.Path, b.Path)
	})

	// MD5sum table
	buf.WriteString("MD5Sum:\n")
	for _, entry := range m.Indices {
		if entry.MD5 != "" {
			writef(" %s %16d %s\n", entry.MD5, entry.Size, entry.Path)
		}
	}

	// SHA1 table
	buf.WriteString("SHA1:\n")
	for _, entry := range m.Indices {
		if entry.SHA1 != "" {
			writef(" %s %16d %s\n", entry.SHA1, entry.Size, entry.Path)
		}
	}

	// SHA256 table
	buf.WriteString("SHA256:\n")
	for _, entry := range m.Indices {
		if entry.SHA256 != "" {
			writef(" %s %16d %s\n", entry.SHA256, entry.Size, entry.Path)
		}
	}

	// SHA512 table
	buf.WriteString("SHA512:\n")
	for _, entry := range m.Indices {
		if entry.SHA512 != "" {
			writef(" %s %16d %s\n", entry.SHA512, entry.Size, entry.Path)
		}
	}

	return buf.Bytes()
}

// ParseRelease parses a plain Release or OpenPGP clearsigned InRelease manifest.
func ParseRelease(data []byte) (*ReleaseManifest, error) {
	plain, err := stripPGPClearsign(data)
	if err != nil {
		return nil, fmt.Errorf("debian: invalid clearsigned Release manifest: %w", err)
	}
	if len(bytes.TrimSpace(plain)) == 0 {
		return nil, errors.New("debian: empty Release manifest")
	}

	paras, err := ParseParagraphs(bytes.NewReader(plain))
	if err != nil {
		return nil, fmt.Errorf("debian: failed parsing Release manifest: %w", err)
	}
	if len(paras) == 0 {
		return nil, errors.New("debian: no paragraphs found in Release manifest")
	}
	if len(paras) > 1 {
		return nil, fmt.Errorf("debian: unexpected extra paragraphs (%d) in Release manifest", len(paras))
	}

	p := paras[0]
	manifest := &ReleaseManifest{
		Origin:      p.Get("Origin"),
		Label:       p.Get("Label"),
		Suite:       p.Get("Suite"),
		Codename:    p.Get("Codename"),
		Date:        p.Get("Date"),
		ValidUntil:  p.Get("Valid-Until"),
		Description: p.Get("Description"),
	}
	if archs := p.Get("Architectures"); archs != "" {
		manifest.Architectures = strings.Fields(archs)
	}
	if comps := p.Get("Components"); comps != "" {
		manifest.Components = strings.Fields(comps)
	}

	byPath := make(map[string]*IndexChecksum)
	tables := []struct {
		field string
		set   func(c *IndexChecksum, digest string)
	}{
		{field: "MD5Sum", set: func(c *IndexChecksum, d string) { c.MD5 = d }},
		{field: "SHA1", set: func(c *IndexChecksum, d string) { c.SHA1 = d }},
		{field: "SHA256", set: func(c *IndexChecksum, d string) { c.SHA256 = d }},
		{field: "SHA512", set: func(c *IndexChecksum, d string) { c.SHA512 = d }},
	}

	for _, tbl := range tables {
		raw := p.Get(tbl.field)
		if strings.TrimSpace(raw) == "" {
			continue
		}
		for line := range strings.SplitSeq(raw, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			fields := strings.Fields(trimmed)
			if len(fields) != 3 {
				return nil, fmt.Errorf("debian: malformed %s entry %q in Release manifest", tbl.field, trimmed)
			}
			digest, sizeStr, relPath := fields[0], fields[1], fields[2]
			sz, err := strconv.ParseInt(sizeStr, 10, 64)
			if err != nil || sz < 0 {
				return nil, fmt.Errorf("debian: invalid size %q for %s in %s table", sizeStr, relPath, tbl.field)
			}

			entry, ok := byPath[relPath]
			if !ok {
				entry = &IndexChecksum{Path: relPath, Size: sz}
				byPath[relPath] = entry
			} else if entry.Size != sz {
				return nil, fmt.Errorf("debian: inconsistent size for %s in %s table (%d vs %d)", relPath, tbl.field, sz, entry.Size)
			}
			tbl.set(entry, digest)
		}
	}

	manifest.Indices = make([]IndexChecksum, 0, len(byPath))
	for _, entry := range byPath {
		manifest.Indices = append(manifest.Indices, *entry)
	}
	slices.SortFunc(manifest.Indices, func(a, b IndexChecksum) int {
		return cmp.Compare(a.Path, b.Path)
	})

	return manifest, nil
}

// ExtractClearsignedBody strictly validates and extracts the signed body from an
// OpenPGP clearsigned message (RFC 4880 §7). It requires data to begin directly with
// "-----BEGIN PGP SIGNED MESSAGE-----" and rejects incomplete blocks or trailing content.
func ExtractClearsignedBody(data []byte) ([]byte, error) {
	const (
		beginHeader = "-----BEGIN PGP SIGNED MESSAGE-----"
		beginSig    = "-----BEGIN PGP SIGNATURE-----"
		endSig      = "-----END PGP SIGNATURE-----"
	)

	if !bytes.HasPrefix(data, []byte(beginHeader)) {
		return nil, errors.New("missing leading PGP clearsign header")
	}

	scanner := bufio.NewScanner(bytes.NewReader(data))
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 16*1024*1024)

	var out bytes.Buffer
	const (
		stateFirstLine = iota
		stateArmorHeaders
		stateBody
		stateSignature
		stateDone
	)
	state := stateFirstLine

	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		switch state {
		case stateFirstLine:
			if line != beginHeader {
				return nil, fmt.Errorf("unexpected clearsign header %q", line)
			}
			state = stateArmorHeaders
		case stateArmorHeaders:
			if strings.TrimSpace(line) == "" {
				state = stateBody
			}
		case stateBody:
			if line == beginSig {
				state = stateSignature
				continue
			}
			// RFC 4880 §7.1 dash-escaped text
			line = strings.TrimPrefix(line, "- ")
			out.WriteString(line)
			out.WriteByte('\n')
		case stateSignature:
			if line == endSig {
				state = stateDone
			}
		case stateDone:
			if strings.TrimSpace(line) != "" {
				return nil, errors.New("unexpected trailing content after PGP signature block")
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan clearsigned manifest: %w", err)
	}
	if state != stateDone {
		return nil, errors.New("incomplete PGP clearsigned manifest (missing END PGP SIGNATURE)")
	}

	return out.Bytes(), nil
}

// stripPGPClearsign extracts the signed body from an OpenPGP clearsigned message (RFC 4880 §7).
// Plain Release manifests without PGP armor are returned unchanged; inputs with content
// prepended before PGP clearsign/signature headers are rejected.
func stripPGPClearsign(data []byte) ([]byte, error) {
	const (
		beginHeader = "-----BEGIN PGP SIGNED MESSAGE-----"
		beginSig    = "-----BEGIN PGP SIGNATURE-----"
	)

	if !bytes.HasPrefix(data, []byte(beginHeader)) {
		if bytes.Contains(data, []byte(beginHeader)) || bytes.Contains(data, []byte(beginSig)) {
			return nil, errors.New("unexpected content before PGP clearsign header")
		}
		return data, nil
	}

	return ExtractClearsignedBody(data)
}

func dedupeStrings(s []string) []string {
	seen := make(map[string]bool, len(s))
	res := make([]string, 0, len(s))
	for _, v := range s {
		if v != "" && !seen[v] {
			seen[v] = true
			res = append(res, v)
		}
	}
	return res
}
