package downloader

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// resumePayload is large enough that a cut at half is clearly not the end.
var resumePayload = bytes.Repeat([]byte("0123456789abcdef"), 4096)

// truncate sends the headers of a full response, the first n body bytes, and
// then drops the connection.
func truncate(t *testing.T, w http.ResponseWriter, header http.Header, n int) {
	t.Helper()
	for key, values := range header {
		w.Header()[key] = values
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(resumePayload)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(resumePayload[:n])
	w.(http.Flusher).Flush()
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		t.Errorf("hijack: %v", err)
		return
	}
	conn.Close()
}

type recordedRequest struct {
	rangeHeader, ifRange string
}

type recorder struct {
	mu       sync.Mutex
	requests []recordedRequest
}

func (r *recorder) add(req *http.Request) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, recordedRequest{req.Header.Get("Range"), req.Header.Get("If-Range")})
	return len(r.requests)
}

func (r *recorder) all() []recordedRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedRequest(nil), r.requests...)
}

func downloadAndCheck(t *testing.T, url string) string {
	t.Helper()
	dest := filepath.Join(t.TempDir(), "jdk.tar.gz")
	if err := newTestDownloader().Download(url, dest); err != nil {
		t.Fatalf("Download error = %v", err)
	}
	data, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, resumePayload) {
		t.Fatalf("downloaded %d bytes, want the %d byte payload intact", len(data), len(resumePayload))
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Error(".part file left behind")
	}
	return dest
}

func TestDownloadResumesWithRangeAfterReset(t *testing.T) {
	const etag = `"zulu-21"`
	half := len(resumePayload) / 2
	var rec recorder
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rec.add(r) == 1 {
			truncate(t, w, http.Header{"Etag": {etag}}, half)
			return
		}
		w.Header().Set("ETag", etag)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(resumePayload))
	}))
	defer server.Close()

	downloadAndCheck(t, server.URL)
	reqs := rec.all()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2", len(reqs))
	}
	if reqs[0].rangeHeader != "" {
		t.Errorf("first request sent Range %q", reqs[0].rangeHeader)
	}
	if want := "bytes=" + strconv.Itoa(half) + "-"; reqs[1].rangeHeader != want || reqs[1].ifRange != etag {
		t.Errorf("retry sent Range %q If-Range %q, want %q %q", reqs[1].rangeHeader, reqs[1].ifRange, want, etag)
	}
}

func TestDownloadResumesAcrossSeveralResets(t *testing.T) {
	const etag = `"android"`
	var rec recorder
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := rec.add(r)
		w.Header().Set("ETag", etag)
		switch n {
		case 1:
			truncate(t, w, http.Header{"Etag": {etag}}, len(resumePayload)/3)
		case 2:
			// Partial response that is itself cut short.
			start := len(resumePayload) / 3
			w.Header().Set("Content-Range", "bytes "+strconv.Itoa(start)+"-"+strconv.Itoa(len(resumePayload)-1)+"/"+strconv.Itoa(len(resumePayload)))
			w.Header().Set("Content-Length", strconv.Itoa(len(resumePayload)-start))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(resumePayload[start : 2*start])
			w.(http.Flusher).Flush()
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		default:
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(resumePayload))
		}
	}))
	defer server.Close()

	downloadAndCheck(t, server.URL)
	reqs := rec.all()
	if len(reqs) != 3 {
		t.Fatalf("server saw %d requests, want 3", len(reqs))
	}
	if want := "bytes=" + strconv.Itoa(2*(len(resumePayload)/3)) + "-"; reqs[2].rangeHeader != want {
		t.Errorf("third request Range %q, want %q", reqs[2].rangeHeader, want)
	}
}

func TestDownloadRestartsWhenServerIgnoresRange(t *testing.T) {
	var rec recorder
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rec.add(r) == 1 {
			truncate(t, w, http.Header{"Etag": {`"v1"`}}, 1000)
			return
		}
		// The resource changed (or ranges are unsupported): a full 200.
		w.Header().Set("ETag", `"v2"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(resumePayload)))
		_, _ = w.Write(resumePayload)
	}))
	defer server.Close()

	downloadAndCheck(t, server.URL)
	if reqs := rec.all(); len(reqs) != 2 || reqs[1].rangeHeader == "" {
		t.Fatalf("requests = %+v, want a ranged retry answered with 200", reqs)
	}
}

func TestDownloadRestartsOnMismatchedContentRange(t *testing.T) {
	var rec recorder
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch rec.add(r) {
		case 1:
			truncate(t, w, http.Header{"Etag": {`"v1"`}}, 1000)
		case 2:
			// Wrong start offset: the bytes must not be appended.
			w.Header().Set("Content-Range", "bytes 0-9/"+strconv.Itoa(len(resumePayload)))
			w.Header().Set("Content-Length", "10")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(resumePayload[:10])
		default:
			_, _ = w.Write(resumePayload)
		}
	}))
	defer server.Close()

	downloadAndCheck(t, server.URL)
	reqs := rec.all()
	if len(reqs) != 3 || reqs[2].rangeHeader != "" {
		t.Fatalf("requests = %+v, want a fresh unranged third request", reqs)
	}
}

func TestDownloadRestartsOnRangeNotSatisfiable(t *testing.T) {
	var rec recorder
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch rec.add(r) {
		case 1:
			truncate(t, w, http.Header{"Etag": {`"v1"`}}, 1000)
		case 2:
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		default:
			_, _ = w.Write(resumePayload)
		}
	}))
	defer server.Close()

	downloadAndCheck(t, server.URL)
	reqs := rec.all()
	if len(reqs) != 3 || reqs[2].rangeHeader != "" {
		t.Fatalf("requests = %+v, want a fresh unranged third request", reqs)
	}
}

func TestDownloadDoesNotResumeWithoutStrongValidator(t *testing.T) {
	for name, header := range map[string]http.Header{
		"none":      {},
		"weak etag": {"Etag": {`W/"v1"`}},
		// Last-Modified too close to Date is a weak validator.
		"fresh last-modified": {
			"Last-Modified": {time.Now().UTC().Format(http.TimeFormat)},
			"Date":          {time.Now().UTC().Format(http.TimeFormat)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var rec recorder
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if rec.add(r) == 1 {
					truncate(t, w, header, 1000)
					return
				}
				_, _ = w.Write(resumePayload)
			}))
			defer server.Close()

			downloadAndCheck(t, server.URL)
			for i, req := range rec.all() {
				if req.rangeHeader != "" || req.ifRange != "" {
					t.Errorf("request %d sent Range %q If-Range %q without a strong validator", i+1, req.rangeHeader, req.ifRange)
				}
			}
		})
	}
}

func TestDownloadResumesWithStrongLastModified(t *testing.T) {
	modified := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	var rec recorder
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rec.add(r) == 1 {
			truncate(t, w, http.Header{"Last-Modified": {modified.Format(http.TimeFormat)}}, 1000)
			return
		}
		http.ServeContent(w, r, "", modified, bytes.NewReader(resumePayload))
	}))
	defer server.Close()

	downloadAndCheck(t, server.URL)
	reqs := rec.all()
	if len(reqs) != 2 || reqs[1].rangeHeader != "bytes=1000-" || reqs[1].ifRange != modified.Format(http.TimeFormat) {
		t.Fatalf("requests = %+v, want a resume from byte 1000 with If-Range Last-Modified", reqs)
	}
}

func TestDownloadIgnoresStalePartFromEarlierRun(t *testing.T) {
	var rec recorder
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		w.Header().Set("ETag", `"v1"`)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(resumePayload))
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "file.bin")
	if err := os.WriteFile(dest+".part", []byte("garbage from an older run"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := newTestDownloader().Download(server.URL, dest); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(dest)
	if !bytes.Equal(data, resumePayload) {
		t.Fatal("stale .part bytes leaked into the download")
	}
	if reqs := rec.all(); len(reqs) != 1 || reqs[0].rangeHeader != "" {
		t.Fatalf("requests = %+v, want one unranged request", reqs)
	}
}

func TestParseContentRange(t *testing.T) {
	tests := []struct {
		in           string
		start, total int64
		ok           bool
	}{
		{"bytes 100-199/200", 100, 200, true},
		{"bytes 0-0/1", 0, 1, true},
		{"bytes 5-9/*", 5, -1, true},
		{"bytes 5-9/9", 0, 0, false},
		{"bytes 9-5/20", 0, 0, false},
		{"bytes */200", 0, 0, false},
		{"items 0-1/2", 0, 0, false},
		{"bytes -1-5/10", 0, 0, false},
		{"", 0, 0, false},
	}
	for _, test := range tests {
		start, total, ok := parseContentRange(test.in)
		if ok != test.ok || (ok && (start != test.start || total != test.total)) {
			t.Errorf("parseContentRange(%q) = %d, %d, %v; want %d, %d, %v", test.in, start, total, ok, test.start, test.total, test.ok)
		}
	}
}

func TestGetBytesNeverSendsRange(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			t.Errorf("GetBytes sent Range %q", r.Header.Get("Range"))
		}
		io.WriteString(w, strings.Repeat("x", 10))
	}))
	defer server.Close()
	if _, err := newTestDownloader().GetBytes(server.URL, 100); err != nil {
		t.Fatal(err)
	}
}
