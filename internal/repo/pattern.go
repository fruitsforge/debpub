package repo

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// compileNameMatcher compiles a package-name filter pattern supporting regex, glob, and plain substring queries.
// Returns the matcher function, the resolved matching mode ("all", "regex", "glob", or "substring"), and any syntax error.
func compileNameMatcher(pattern string) (func(string) bool, string, error) {
	if pattern == "" {
		return func(string) bool { return true }, "all", nil
	}

	if isRegexPattern(pattern) {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, "regex", fmt.Errorf("invalid regex pattern %q: %w", pattern, err)
		}
		return re.MatchString, "regex", nil
	}

	if strings.ContainsAny(pattern, "*?[") {
		if _, err := path.Match(pattern, ""); err != nil {
			return nil, "glob", fmt.Errorf("invalid glob pattern %q: %w", pattern, err)
		}
		return func(name string) bool {
			matched, err := path.Match(pattern, name)
			return err == nil && matched
		}, "glob", nil
	}

	return func(name string) bool {
		return strings.Contains(name, pattern)
	}, "substring", nil
}

// isRegexPattern detects explicit regular expression constructs so glob patterns like "lib*"
// and Debian package names like "g++" are not misclassified as regular expressions.
func isRegexPattern(pattern string) bool {
	if strings.ContainsAny(pattern, "^$()|\\") {
		return true
	}
	return strings.Contains(pattern, ".*") ||
		strings.Contains(pattern, ".+") ||
		strings.Contains(pattern, "]+") ||
		strings.Contains(pattern, "]*")
}
