package java

import (
	javasvc "aem/internal/java"
	"aem/internal/manager"
	"aem/internal/platform"
	"aem/pkg/downloader"
	"aem/pkg/logger"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

type JavaExtension struct {
	manager.BaseExtension
	platform   platform.Info
	downloader *downloader.Downloader
}

type JavaRelease struct {
	JavaVersion   []int  `json:"java_version"`
	Name          string `json:"name"`
	DownloadURL   string `json:"download_url"`
	LibCType      string `json:"lib_c_type"`
	CracSupported bool   `json:"crac_supported"`
}

// maxMetadataBytes bounds the Azul metadata response read into memory.
const maxMetadataBytes = 16 << 20

func NewJavaExtension() *JavaExtension {
	return newJavaExtension("https://api.azul.com/metadata/v1/zulu/packages/", platform.GetInfo())
}

func newJavaExtension(baseURL string, target platform.Info) *JavaExtension {
	return &JavaExtension{
		BaseExtension: manager.BaseExtension{BaseUrl: baseURL},
		platform:      target,
		downloader:    downloader.New(logger.New(false)),
	}
}

func (n *JavaExtension) CheckVersion(version string) (bool, error) {
	version = normalizedVersion(version)
	releases, err := n.fetchReleases(version)
	if err != nil {
		return false, err
	}
	for _, release := range releases {
		if releaseVersion(release) == version {
			return true, nil
		}
	}
	return false, nil
}

func (n *JavaExtension) ListVersions(version *string) ([]string, error) {
	requested := ""
	if version != nil {
		requested = normalizedVersion(*version)
	}
	releases, err := n.fetchReleases(requested)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{})
	versions := []string{}
	for _, release := range releases {
		current := releaseVersion(release)
		if requested != "" && !matchesVersion(current, requested) {
			continue
		}
		if _, exists := seen[current]; exists {
			continue
		}
		seen[current] = struct{}{}
		versions = append(versions, current)
	}
	return versions, nil
}

func (n *JavaExtension) GetDownloadURL(version string) (string, error) {
	version = normalizedVersion(version)
	releases, err := n.fetchReleases(version)
	if err != nil {
		return "", err
	}
	for _, release := range releases {
		if releaseVersion(release) == version && release.DownloadURL != "" {
			return release.DownloadURL, nil
		}
	}
	return "", fmt.Errorf("Zulu JDK version %s not found for this platform", version)
}

// fetchReleases returns the host's Zulu JDK releases, newest first. Linux
// requests tar.gz because Azul publishes Linux zip archives only for glibc
// x64; musl packages that os=linux also returns are filtered out on glibc
// hosts, CRaC builds are skipped, and the result is sorted client-side
// instead of trusting the server order.
func (n *JavaExtension) fetchReleases(javaVersion string) ([]JavaRelease, error) {
	osName, arch, err := n.platform.AzulTarget()
	if err != nil {
		return nil, err
	}
	endpoint, err := url.Parse(n.BaseUrl)
	if err != nil {
		return nil, fmt.Errorf("invalid Azul metadata URL: %w", err)
	}
	archiveType := "zip"
	if n.platform.OS == "linux" {
		archiveType = "tar.gz"
	}
	query := endpoint.Query()
	query.Set("archive_type", archiveType)
	query.Set("arch", arch)
	query.Set("os", osName)
	if bitness := n.platform.AzulHWBitness(); bitness != "" {
		query.Set("hw_bitness", bitness)
	}
	query.Set("java_package_type", "jdk")
	query.Set("page_size", "1000")
	query.Set("availability_types", "CA")
	query.Set("release_status", "ga")
	query.Set("javafx_bundled", "false")
	query.Set("crac_supported", "false")
	query.Set("include_fields", "lib_c_type,crac_supported")
	if javaVersion != "" {
		query.Set("java_version", javaVersion)
	}
	endpoint.RawQuery = query.Encode()

	body, err := n.downloader.GetBytes(endpoint.String(), maxMetadataBytes)
	if err != nil {
		return nil, err
	}
	var releases []JavaRelease
	if err := json.Unmarshal(body, &releases); err != nil {
		return nil, fmt.Errorf("failed to parse JSON: %w", err)
	}

	selected := make([]JavaRelease, 0, len(releases))
	for _, release := range releases {
		if len(release.JavaVersion) == 0 || release.CracSupported || strings.Contains(strings.ToLower(release.Name), "-crac-") {
			continue
		}
		if n.platform.OS == "linux" && isMusl(release) != n.platform.IsMusl() {
			continue
		}
		selected = append(selected, release)
	}
	sort.SliceStable(selected, func(i, j int) bool {
		return compareVersions(selected[i].JavaVersion, selected[j].JavaVersion) > 0
	})
	return selected, nil
}

// normalizedVersion trims spaces and a leading "v" and rewrites legacy
// "1.8"-style versions to the form Azul reports ("8", "8.0.392"), so a
// "1.8" request matches the [8, 0, ...] java_version of its releases.
func normalizedVersion(version string) string {
	if normalized, err := javasvc.NormalizeVersionSpec(version); err == nil {
		return normalized
	}
	return strings.TrimPrefix(strings.TrimSpace(version), "v")
}

// matchesVersion reports whether version equals requested or continues it at
// a component boundary, so "17.0.1" matches 17.0.1.2 but not 17.0.10.
func matchesVersion(version, requested string) bool {
	return version == requested || strings.HasPrefix(version, requested+".")
}

func isMusl(release JavaRelease) bool {
	if libc := strings.ToLower(release.LibCType); libc != "" {
		return libc == "musl"
	}
	return strings.Contains(strings.ToLower(release.Name), "musl")
}

// compareVersions orders numeric version components; when one is a prefix of
// the other, the longer one is newer.
func compareVersions(left, right []int) int {
	for i := 0; i < len(left) && i < len(right); i++ {
		if left[i] != right[i] {
			if left[i] < right[i] {
				return -1
			}
			return 1
		}
	}
	return len(left) - len(right)
}

func releaseVersion(release JavaRelease) string {
	parts := make([]string, len(release.JavaVersion))
	for i, value := range release.JavaVersion {
		parts[i] = strconv.Itoa(value)
	}
	return strings.Join(parts, ".")
}
