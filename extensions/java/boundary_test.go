package java

import (
	"aem/internal/platform"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestJavaExtensionMatchesVersionComponentBoundaries(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		for key, want := range map[string]string{"os": "linux", "arch": "aarch64", "archive_type": "tar.gz", "crac_supported": "false"} {
			if got := q.Get(key); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
		// The server is not trusted to filter on component boundaries, libc
		// or CRaC, nor to sort.
		_, _ = w.Write([]byte(`[
  {"java_version":[17,0,10],"lib_c_type":"glibc"},
  {"java_version":[17,0,1],"lib_c_type":"glibc"},
  {"java_version":[17,0,11],"lib_c_type":"glibc"},
  {"java_version":[17,0,1,2],"lib_c_type":"glibc"},
  {"java_version":[17,0,1,5],"lib_c_type":"musl"},
  {"java_version":[17,0,1,6],"name":"zulu17-linux_musl_aarch64.tar.gz"},
  {"java_version":[17,0,1,7],"lib_c_type":"glibc","crac_supported":true},
  {"java_version":[17,0,1,8],"name":"zulu17.0.1.8-ca-crac-jdk-linux_aarch64.tar.gz"},
  {"java_version":[]}
]`))
	}))
	defer server.Close()

	extension := newJavaExtension(server.URL, platform.Info{OS: "linux", Arch: "arm64", Libc: platform.LibcGNU})
	versions, err := extension.ListVersions(stringPtr("17.0.1"))
	if err != nil {
		t.Fatalf("ListVersions() error = %v", err)
	}
	if want := []string{"17.0.1.2", "17.0.1"}; !reflect.DeepEqual(versions, want) {
		t.Fatalf("ListVersions(17.0.1) = %v, want %v", versions, want)
	}
	versions, err = extension.ListVersions(stringPtr("17"))
	if err != nil {
		t.Fatalf("ListVersions() error = %v", err)
	}
	if want := []string{"17.0.11", "17.0.10", "17.0.1.2", "17.0.1"}; !reflect.DeepEqual(versions, want) {
		t.Fatalf("ListVersions(17) = %v, want %v", versions, want)
	}
	if found, err := extension.CheckVersion("17.0.1.5"); err != nil || found {
		t.Fatalf("CheckVersion(musl-only 17.0.1.5) = %v, %v; want false on glibc", found, err)
	}
}

func TestJavaExtensionMuslHostKeepsOnlyMuslPackages(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("os"); got != "linux_musl" {
			t.Errorf("os = %q, want linux_musl", got)
		}
		_, _ = w.Write([]byte(`[
  {"java_version":[21,0,5],"lib_c_type":"musl"},
  {"java_version":[21,0,6],"lib_c_type":"glibc"}
]`))
	}))
	defer server.Close()

	extension := newJavaExtension(server.URL, platform.Info{OS: "linux", Arch: "amd64", Libc: platform.LibcMusl})
	versions, err := extension.ListVersions(stringPtr("21"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"21.0.5"}; !reflect.DeepEqual(versions, want) {
		t.Fatalf("ListVersions() = %v, want %v", versions, want)
	}
}
