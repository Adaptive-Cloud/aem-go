package java

import (
	"aem/pkg/errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// versionSpecPattern accepts the version specs users may pass (17, 17.0,
// 17.0.12, 17.0.21.1) once the leading "v" has been removed. Anything else
// (paths, "..", qualifiers) is rejected before it reaches the filesystem.
var versionSpecPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

// installedDirPattern matches the directory names createVersionString
// produces below $AEM_HOME/sys_installed/java.
var installedDirPattern = regexp.MustCompile(`^v[0-9]+(\.[0-9]+)*$`)

// legacySpecPattern matches the pre-Java 9 "1.x" naming (1.8, 1.8.0,
// 1.8.0_392). Azul accepts such a java_version filter but reports
// java_version as [8, 0, 392], and installs are named after that.
var legacySpecPattern = regexp.MustCompile(`^1\.([1-8])((?:\.[0-9]+)*)(?:_([0-9]+))?$`)

// validateVersionSpec normalizes spec (trims spaces and a leading "v", and
// rewrites legacy "1.8"-style versions to "8"-style ones) and returns an
// error when it is empty or not a dotted numeric version.
func validateVersionSpec(spec string) (string, error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" || trimmed == "v" {
		return "", errors.NewValidationError("JDK version is required")
	}
	normalized := normalizeLegacySpec(strings.TrimPrefix(trimmed, "v"))
	if !versionSpecPattern.MatchString(normalized) {
		return "", errors.NewValidationError(fmt.Sprintf("invalid JDK version %q: expected a version such as 17, 17.0 or 17.0.12", spec))
	}
	return normalized, nil
}

// NormalizeVersionSpec validates a JDK version spec and returns it in the
// form Azul reports versions in: without a leading "v", and with legacy
// "1.x" versions rewritten ("1.8" -> "8", "1.8.0_392" -> "8.0.392").
func NormalizeVersionSpec(spec string) (string, error) {
	return validateVersionSpec(spec)
}

// normalizeLegacySpec rewrites "1.8" to "8", "1.8.0" to "8.0" and
// "1.8.0_392" to "8.0.392". Other values are returned unchanged.
func normalizeLegacySpec(spec string) string {
	match := legacySpecPattern.FindStringSubmatch(spec)
	if match == nil {
		return spec
	}
	major, rest, update := match[1], match[2], match[3]
	if update != "" {
		if rest == "" {
			// "1.8_392" is not a Java version string; leave it to be rejected.
			return spec
		}
		rest += "." + update
	}
	return major + rest
}

// matchesVersionSpec reports whether version (without "v") equals spec or
// starts with spec followed by a component separator, so "17.0.1" matches
// "17.0.1" and "17.0.1.2" but not "17.0.10".
func matchesVersionSpec(version, spec string) bool {
	return version == spec || strings.HasPrefix(version, spec+".")
}

// parseVersionParts converts "17.0.12" (with or without "v") to its numeric
// components. ok is false when any component is not a number.
func parseVersionParts(version string) (parts []int, ok bool) {
	version = strings.TrimPrefix(version, "v")
	if version == "" {
		return nil, false
	}
	fields := strings.Split(version, ".")
	parts = make([]int, len(fields))
	for i, field := range fields {
		value, err := strconv.Atoi(field)
		if err != nil || value < 0 {
			return nil, false
		}
		parts[i] = value
	}
	return parts, true
}

// compareVersionParts orders numeric versions component by component. When
// one is a prefix of the other the longer one is newer (17.0.21.1 > 17.0.21).
// Azul versions often have four or five components, which semver cannot
// compare.
func compareVersionParts(left, right []int) int {
	for i := 0; i < len(left) && i < len(right); i++ {
		if left[i] != right[i] {
			if left[i] < right[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(left) < len(right):
		return -1
	case len(left) > len(right):
		return 1
	default:
		return 0
	}
}

// compareVersionStrings compares two dotted numeric versions; values that do
// not parse sort before those that do and fall back to string order.
func compareVersionStrings(left, right string) int {
	lp, lok := parseVersionParts(left)
	rp, rok := parseVersionParts(right)
	switch {
	case lok && rok:
		return compareVersionParts(lp, rp)
	case lok:
		return 1
	case rok:
		return -1
	default:
		return strings.Compare(left, right)
	}
}

// validateArchiveName checks the package name returned by the Azul metadata
// API before it is used as a file name: it must be a single path component
// and name a supported archive type.
func validateArchiveName(name string) error {
	switch {
	case name == "", name == ".", name == "..":
		return errors.NewValidationError(fmt.Sprintf("invalid Zulu JDK package name %q", name))
	case strings.ContainsAny(name, `/\:`), strings.Contains(name, ".."), filepath.Base(name) != name:
		return errors.NewValidationError(fmt.Sprintf("invalid Zulu JDK package name %q: must be a plain file name", name))
	}
	lower := strings.ToLower(name)
	if !strings.HasSuffix(lower, ".zip") && !strings.HasSuffix(lower, ".tar.gz") {
		return errors.NewValidationError(fmt.Sprintf("unsupported Zulu JDK archive %q: expected .zip or .tar.gz", name))
	}
	return nil
}
