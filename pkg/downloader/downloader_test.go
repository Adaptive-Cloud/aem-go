package downloader

import (
	"aem/pkg/logger"
	"aem/pkg/process"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newTestDownloader() *Downloader {
	d := New(logger.New(false))
	d.retryBaseDelay = time.Millisecond
	return d
}

func TestNewClientKeepsProxyAndSetsTimeouts(t *testing.T) {
	d := New(logger.New(false))
	transport, ok := d.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("client transport is %T, want *http.Transport", d.client.Transport)
	}
	if transport.Proxy == nil {
		t.Error("transport dropped ProxyFromEnvironment")
	}
	if transport.TLSHandshakeTimeout == 0 || transport.ResponseHeaderTimeout == 0 || transport.DialContext == nil {
		t.Error("transport is missing connection timeouts")
	}
	if d.client.Timeout != 0 {
		t.Error("an overall client timeout would abort large downloads")
	}
}

func TestDownloadRetriesTransientStatus(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			io.WriteString(w, "payload")
		}
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "nested", "file.bin")
	if err := newTestDownloader().Download(server.URL, dest); err != nil {
		t.Fatalf("Download error = %v", err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("server saw %d requests, want 3", got)
	}
	data, err := os.ReadFile(dest)
	if err != nil || string(data) != "payload" {
		t.Fatalf("dest = %q, %v", data, err)
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Error(".part file left behind after a successful download")
	}
}

func TestDownloadGivesUpAfterMaxAttempts(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "file.bin")
	err := newTestDownloader().Download(server.URL, dest)
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("Download error = %v, want a 502 error", err)
	}
	if got := calls.Load(); got != maxAttempts {
		t.Fatalf("server saw %d requests, want %d", got, maxAttempts)
	}
	assertNoFiles(t, dest)
}

func TestDownloadDoesNotRetryClientErrors(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.NotFound(w, r)
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "file.bin")
	if err := newTestDownloader().Download(server.URL, dest); err == nil {
		t.Fatal("Download succeeded for a 404")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("server saw %d requests, want 1", got)
	}
	assertNoFiles(t, dest)
}

func TestDownloadTruncatedBodyKeepsExistingFile(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		// Promise more bytes than are sent, then drop the connection.
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "short")
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("response writer cannot be hijacked")
			return
		}
		conn, _, err := hj.Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "file.bin")
	if err := os.WriteFile(dest, []byte("previous"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := newTestDownloader().Download(server.URL, dest); err == nil {
		t.Fatal("Download succeeded for a truncated body")
	}
	if got := calls.Load(); got != maxAttempts {
		t.Fatalf("server saw %d requests, want %d retries of a truncated body", got, maxAttempts)
	}
	data, _ := os.ReadFile(dest)
	if string(data) != "previous" {
		t.Fatalf("existing destination was clobbered: %q", data)
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Error(".part file left behind after a failed download")
	}
}

func TestDownloadRetriesStalledBody(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	defer close(release)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Length", "7")
			io.WriteString(w, "pay")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		io.WriteString(w, "payload")
	}))
	defer server.Close()

	d := newTestDownloader()
	d.idleTimeout = 100 * time.Millisecond
	dest := filepath.Join(t.TempDir(), "file.bin")
	if err := d.Download(server.URL, dest); err != nil {
		t.Fatalf("Download error = %v", err)
	}
	data, _ := os.ReadFile(dest)
	if string(data) != "payload" {
		t.Fatalf("dest = %q", data)
	}
}

func TestDownloadHonorsCancellationDuringBackoff(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	process.SetContext(ctx)
	defer process.SetContext(nil)

	d := newTestDownloader()
	d.retryBaseDelay = time.Hour
	time.AfterFunc(50*time.Millisecond, cancel)

	start := time.Now()
	err := d.Download(server.URL, filepath.Join(t.TempDir(), "file.bin"))
	if err == nil || !strings.Contains(err.Error(), "cancel") {
		t.Fatalf("Download error = %v, want a cancellation error", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("cancellation did not interrupt the backoff")
	}
}

func TestGetBytes(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/flaky":
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			io.WriteString(w, "hello")
		case "/big":
			io.WriteString(w, strings.Repeat("x", 64))
		case "/big-chunked":
			w.(http.Flusher).Flush() // no Content-Length
			io.WriteString(w, strings.Repeat("x", 64))
		case "/ok":
			io.WriteString(w, "hello")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	d := newTestDownloader()
	if data, err := d.GetBytes(server.URL+"/flaky", 1024); err != nil || string(data) != "hello" {
		t.Fatalf("GetBytes(flaky) = %q, %v", data, err)
	}
	if data, err := d.GetBytes(server.URL+"/ok", 5); err != nil || string(data) != "hello" {
		t.Fatalf("GetBytes(ok, exact limit) = %q, %v", data, err)
	}
	for _, path := range []string{"/big", "/big-chunked"} {
		if _, err := d.GetBytes(server.URL+path, 16); err == nil || !strings.Contains(err.Error(), "limit") {
			t.Errorf("GetBytes(%s) error = %v, want a size-limit error", path, err)
		}
	}
	if _, err := d.GetBytes(server.URL+"/missing", 16); err == nil {
		t.Error("GetBytes succeeded for a 404")
	}
}

func TestGetHTMLRetriesAndReturnsBody(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "<html></html>")
	}))
	defer server.Close()

	body, err := newTestDownloader().GetHTML(server.URL)
	if err != nil {
		t.Fatalf("GetHTML error = %v", err)
	}
	data, err := io.ReadAll(body)
	if err != nil || string(data) != "<html></html>" {
		t.Fatalf("GetHTML body = %q, %v", data, err)
	}
	if err := body.Close(); err != nil {
		t.Fatalf("Close error = %v", err)
	}
}

func TestParseRetryAfter(t *testing.T) {
	tests := map[string]time.Duration{
		"":     0,
		"abc":  0,
		"-1":   0,
		"2":    2 * time.Second,
		"3600": maxRetryAfter,
	}
	for value, want := range tests {
		if got := parseRetryAfter(value); got != want {
			t.Errorf("parseRetryAfter(%q) = %s, want %s", value, got, want)
		}
	}
}

func assertNoFiles(t *testing.T, dest string) {
	t.Helper()
	for _, path := range []string{dest, dest + ".part"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s exists after a failed download", path)
		}
	}
}
