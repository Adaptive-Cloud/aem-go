package java

import (
	"aem/internal/platform"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

// Azul accepts java_version=1.8 but reports java_version [8, 0, ...]; the
// legacy spec must still match those releases.
func TestJavaExtensionAcceptsLegacyJava8Spec(t *testing.T) {
	var queried []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queried = append(queried, r.URL.Query().Get("java_version"))
		_, _ = w.Write([]byte(`[
  {"java_version":[8,0,514],"lib_c_type":"glibc","download_url":"https://example.invalid/zulu8.0.514.tar.gz"},
  {"java_version":[8,0,452],"lib_c_type":"glibc","download_url":"https://example.invalid/zulu8.0.452.tar.gz"}
]`))
	}))
	defer server.Close()

	extension := newJavaExtension(server.URL, platform.Info{OS: "linux", Arch: "amd64", Libc: platform.LibcGNU})
	versions, err := extension.ListVersions(stringPtr("1.8"))
	if err != nil {
		t.Fatalf("ListVersions(1.8) error = %v", err)
	}
	if want := []string{"8.0.514", "8.0.452"}; !reflect.DeepEqual(versions, want) {
		t.Fatalf("ListVersions(1.8) = %v, want %v", versions, want)
	}
	if found, err := extension.CheckVersion("1.8.0_452"); err != nil || !found {
		t.Fatalf("CheckVersion(1.8.0_452) = %v, %v; want true", found, err)
	}
	url, err := extension.GetDownloadURL("1.8.0_514")
	if err != nil || url != "https://example.invalid/zulu8.0.514.tar.gz" {
		t.Fatalf("GetDownloadURL(1.8.0_514) = %q, %v", url, err)
	}
	for _, q := range queried {
		if q != "8" && q != "8.0.452" && q != "8.0.514" {
			t.Errorf("java_version query = %q, want the normalized spec", q)
		}
	}
}
