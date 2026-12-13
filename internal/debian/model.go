package debian

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Paragraph represents raw RFC 822 key-value pairs preserving original field ordering.
type Paragraph struct {
	Order  []string
	Fields map[string]string
}

// NewParagraph creates a new empty Paragraph.
func NewParagraph() *Paragraph {
	return &Paragraph{
		Order:  make([]string, 0),
		Fields: make(map[string]string),
	}
}

// Set sets a key-value pair, appending to Order if key is not yet present.
func (p *Paragraph) Set(key, value string) {
	if _, exists := p.Fields[key]; !exists {
		p.Order = append(p.Order, key)
	}
	p.Fields[key] = value
}

// Get returns the value of key or empty string if not present. Lookups are case-insensitive per RFC 822.
func (p *Paragraph) Get(key string) string {
	if val, ok := p.Fields[key]; ok {
		return val
	}
	lower := strings.ToLower(key)
	for k, v := range p.Fields {
		if strings.ToLower(k) == lower {
			return v
		}
	}
	return ""
}

// PackageControl holds the parsed binary control file specification (deb-control(5)).
type PackageControl struct {
	Package       string            `deb822:"Package" json:"package"`
	Version       string            `deb822:"Version" json:"version"`
	Architecture  string            `deb822:"Architecture" json:"architecture"`
	Maintainer    string            `deb822:"Maintainer" json:"maintainer"`
	InstalledSize int64             `deb822:"Installed-Size,omitempty" json:"installed_size,omitempty"`
	Section       string            `deb822:"Section,omitempty" json:"section,omitempty"`
	Priority      string            `deb822:"Priority,omitempty" json:"priority,omitempty"`
	Essential     string            `deb822:"Essential,omitempty" json:"essential,omitempty"`
	Depends       string            `deb822:"Depends,omitempty" json:"depends,omitempty"`
	PreDepends    string            `deb822:"Pre-Depends,omitempty" json:"pre_depends,omitempty"`
	Recommends    string            `deb822:"Recommends,omitempty" json:"recommends,omitempty"`
	Suggests      string            `deb822:"Suggests,omitempty" json:"suggests,omitempty"`
	Conflicts     string            `deb822:"Conflicts,omitempty" json:"conflicts,omitempty"`
	Breaks        string            `deb822:"Breaks,omitempty" json:"breaks,omitempty"`
	Replaces      string            `deb822:"Replaces,omitempty" json:"replaces,omitempty"`
	Provides      string            `deb822:"Provides,omitempty" json:"provides,omitempty"`
	Description   string            `deb822:"Description" json:"description"`
	Homepage      string            `deb822:"Homepage,omitempty" json:"homepage,omitempty"`
	CustomFields  map[string]string `deb822:",extra" json:"custom_fields,omitempty"` // Preserves custom/vendor X-* fields
}

// PackageStanza represents a complete entry in a Debian Packages index file.
type PackageStanza struct {
	PackageControl

	// Repository-managed fields (added during repository indexing)
	Filename string `deb822:"Filename" json:"filename"`
	Size     int64  `deb822:"Size" json:"size"`
	SHA256   string `deb822:"SHA256" json:"sha256"`
	SHA512   string `deb822:"SHA512,omitempty" json:"sha512,omitempty"`
	SHA1     string `deb822:"SHA1,omitempty" json:"sha1,omitempty"`
	MD5sum   string `deb822:"MD5sum,omitempty" json:"md5sum,omitempty"`
}

// IndexChecksum holds a file record in the Release manifest checksum tables.
type IndexChecksum struct {
	Path   string
	Size   int64
	MD5    string
	SHA1   string
	SHA256 string
	SHA512 string
}

// ReleaseManifest represents the dists/<codename>/Release specification.
type ReleaseManifest struct {
	Origin        string          `deb822:"Origin,omitempty"`
	Label         string          `deb822:"Label,omitempty"`
	Suite         string          `deb822:"Suite,omitempty"`
	Codename      string          `deb822:"Codename"`
	Date          string          `deb822:"Date"`
	ValidUntil    string          `deb822:"Valid-Until,omitempty"`
	Architectures []string        `deb822:"Architectures"`
	Components    []string        `deb822:"Components"`
	Description   string          `deb822:"Description,omitempty"`
	Indices       []IndexChecksum `deb822:",checksums"`
}

// ToParagraph converts a PackageStanza into a Debian RFC 822 Paragraph.
func (s *PackageStanza) ToParagraph() *Paragraph {
	p := NewParagraph()
	p.Set("Package", s.Package)
	p.Set("Version", s.Version)
	p.Set("Architecture", s.Architecture)
	p.Set("Maintainer", s.Maintainer)
	if s.InstalledSize > 0 {
		p.Set("Installed-Size", strconv.FormatInt(s.InstalledSize, 10))
	}
	if s.Section != "" {
		p.Set("Section", s.Section)
	}
	if s.Priority != "" {
		p.Set("Priority", s.Priority)
	}
	if s.Essential != "" {
		p.Set("Essential", s.Essential)
	}
	if s.Depends != "" {
		p.Set("Depends", s.Depends)
	}
	if s.PreDepends != "" {
		p.Set("Pre-Depends", s.PreDepends)
	}
	if s.Recommends != "" {
		p.Set("Recommends", s.Recommends)
	}
	if s.Suggests != "" {
		p.Set("Suggests", s.Suggests)
	}
	if s.Conflicts != "" {
		p.Set("Conflicts", s.Conflicts)
	}
	if s.Breaks != "" {
		p.Set("Breaks", s.Breaks)
	}
	if s.Replaces != "" {
		p.Set("Replaces", s.Replaces)
	}
	if s.Provides != "" {
		p.Set("Provides", s.Provides)
	}
	if s.Homepage != "" {
		p.Set("Homepage", s.Homepage)
	}
	if len(s.CustomFields) > 0 {
		customKeys := make([]string, 0, len(s.CustomFields))
		for k := range s.CustomFields {
			customKeys = append(customKeys, k)
		}
		slices.Sort(customKeys)
		for _, k := range customKeys {
			p.Set(k, s.CustomFields[k])
		}
	}
	p.Set("Filename", s.Filename)
	p.Set("Size", strconv.FormatInt(s.Size, 10))
	p.Set("SHA256", s.SHA256)
	if s.SHA512 != "" {
		p.Set("SHA512", s.SHA512)
	}
	if s.SHA1 != "" {
		p.Set("SHA1", s.SHA1)
	}
	if s.MD5sum != "" {
		p.Set("MD5sum", s.MD5sum)
	}
	p.Set("Description", s.Description)
	return p
}

// Format deb822 string output for a Paragraph
func (p *Paragraph) String() string {
	var sb strings.Builder
	writef := func(format string, a ...any) {
		_, _ = fmt.Fprintf(&sb, format, a...)
	}

	for _, key := range p.Order {
		val := p.Fields[key]
		lines := strings.Split(val, "\n")
		if len(lines) == 1 {
			writef("%s: %s\n", key, val)
			continue
		}
		if lines[0] == "" {
			writef("%s:\n", key)
		} else {
			writef("%s: %s\n", key, lines[0])
		}
		for _, line := range lines[1:] {
			if strings.TrimSpace(line) == "" {
				sb.WriteString(" .\n")
			} else {
				sb.WriteString(" " + line + "\n")
			}
		}
	}
	return sb.String()
}
