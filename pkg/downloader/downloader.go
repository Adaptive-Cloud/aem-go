package downloader

import (
	"aem/pkg/errors"
	"aem/pkg/logger"
	"aem/pkg/process"
	"aem/pkg/progress"
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// maxAttempts is the number of times a transient failure is tried.
	maxAttempts = 3

	dialTimeout           = 30 * time.Second
	tlsHandshakeTimeout   = 30 * time.Second
	responseHeaderTimeout = 60 * time.Second
	defaultIdleTimeout    = 2 * time.Minute
	defaultRetryBaseDelay = time.Second
	maxRetryAfter         = 30 * time.Second
)

type Downloader struct {
	logger *logger.Logger
	client *http.Client

	// retryBaseDelay is the first backoff delay; it doubles per attempt.
	retryBaseDelay time.Duration
	// idleTimeout aborts (and retries) a transfer whose body stops delivering
	// data for this long. There is deliberately no overall timeout because
	// JDK and Android archives can take many minutes on slow links.
	idleTimeout time.Duration
}

func New(logger *logger.Logger) *Downloader {
	return &Downloader{
		logger:         logger,
		client:         newHTTPClient(),
		retryBaseDelay: defaultRetryBaseDelay,
		idleTimeout:    defaultIdleTimeout,
	}
}

// newHTTPClient clones the default transport so proxy settings from the
// environment keep working, and bounds the connection phases so a stalled
// server cannot hang the CLI forever.
func newHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: 30 * time.Second,
	}).DialContext
	transport.TLSHandshakeTimeout = tlsHandshakeTimeout
	transport.ResponseHeaderTimeout = responseHeaderTimeout
	return &http.Client{Transport: transport}
}

// errStalled marks a body read that was aborted by the idle watchdog.
var errStalled = stderrors.New("no data received before the idle timeout")

// retryableError marks a failure that is worth another attempt.
type retryableError struct {
	err        error
	retryAfter time.Duration
	// restart asks Download to discard the partial file before retrying.
	restart bool
}

func (e *retryableError) Error() string { return e.err.Error() }
func (e *retryableError) Unwrap() error { return e.err }

// Download fetches url into destPath. The body is written to destPath+".part"
// and only renamed into place after the whole body was copied and the file
// closed successfully, so a failed or interrupted download never leaves a
// truncated file at destPath. Transient failures are retried; when the server
// supplied a usable validator, a retry resumes from the bytes already in the
// .part file with a Range/If-Range request instead of starting over.
func (d *Downloader) Download(url, destPath string) error {
	d.logger.Debug("Downloading from: %s", url)

	if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
		return errors.NewDownloadError("failed to create destination directory", err)
	}

	partPath := destPath + ".part"
	state := &resumeState{total: -1}
	err := d.withRetries(url, func(ctx context.Context, attempt int) error {
		return d.downloadOnce(ctx, url, partPath, destPath, state)
	})
	if err != nil {
		_ = os.Remove(partPath)
		return err
	}

	if err := os.Rename(partPath, destPath); err != nil {
		_ = os.Remove(partPath)
		return errors.NewDownloadError("failed to move the downloaded file into place", err)
	}

	d.logger.Debug("Successfully downloaded to: %s", destPath)
	return nil
}

// resumeState carries what a retry needs to resume a partial download. The
// .part file is only resumed when validator is set, i.e. it was written in
// this Download call from a full (200) response that identified its
// representation, so stale bytes from an earlier run are never reused.
type resumeState struct {
	// validator is the If-Range value: a strong ETag, or a Last-Modified
	// date that qualifies as a strong validator. Empty disables resuming.
	validator string
	// total is the full body size in bytes, or -1 when unknown.
	total int64
}

func (s *resumeState) reset() {
	s.validator = ""
	s.total = -1
}

func (d *Downloader) downloadOnce(ctx context.Context, url, partPath, destPath string, state *resumeState) error {
	var offset int64
	if state.validator != "" {
		if info, err := os.Stat(partPath); err == nil && info.Mode().IsRegular() {
			offset = info.Size()
		}
	}
	header := http.Header{}
	if offset > 0 {
		header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		header.Set("If-Range", state.validator)
		d.logger.Debug("Resuming %s from byte %d", url, offset)
	}

	resp, stop, err := d.get(ctx, url, header)
	if err != nil {
		var retryable *retryableError
		if stderrors.As(err, &retryable) && retryable.restart {
			// The partial file no longer matches the resource: start over.
			state.reset()
		}
		return err
	}
	defer stop()
	defer resp.Body.Close()

	var out *os.File
	expected := int64(-1) // bytes this response should deliver
	if resp.StatusCode == http.StatusPartialContent {
		start, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != offset || (state.total >= 0 && total >= 0 && total != state.total) {
			state.reset()
			return &retryableError{err: errors.NewDownloadError(
				fmt.Sprintf("server returned an unexpected range %q when resuming from byte %d", resp.Header.Get("Content-Range"), offset), nil)}
		}
		if total >= 0 {
			state.total = total
		}
		out, err = os.OpenFile(partPath, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return errors.NewDownloadError("failed to open partial download", err)
		}
		expected = resp.ContentLength
	} else {
		// A full response (first attempt, a server without range support, or
		// a changed resource): start the .part file from scratch.
		offset = 0
		state.validator = resumeValidator(resp)
		state.total = resp.ContentLength
		out, err = os.Create(partPath)
		if err != nil {
			return errors.NewDownloadError("failed to create destination file", err)
		}
		expected = resp.ContentLength
	}
	closed := false
	defer func() {
		if !closed {
			_ = out.Close()
		}
	}()

	tracker := progress.New("Downloading "+filepath.Base(destPath), state.total)
	defer tracker.Finish()
	if offset > 0 {
		tracker.Set(offset)
	}

	body := &readErrRecorder{r: resp.Body}
	written, copyErr := io.Copy(out, progress.NewWriter(body, tracker))
	if copyErr != nil {
		if body.err != nil {
			// The network side failed (reset, truncation, stall): retry,
			// keeping the bytes already written so the retry can resume.
			return &retryableError{err: errors.NewDownloadError("failed to read downloaded content", readCause(body.err))}
		}
		return errors.NewDownloadError("failed to write downloaded content", copyErr)
	}
	if expected >= 0 && written != expected {
		return &retryableError{err: errors.NewDownloadError(
			fmt.Sprintf("download incomplete: received %d of %d bytes", written, expected), nil)}
	}
	if state.total >= 0 && offset+written != state.total {
		return &retryableError{err: errors.NewDownloadError(
			fmt.Sprintf("download incomplete: have %d of %d bytes", offset+written, state.total), nil)}
	}

	closed = true
	if err := out.Close(); err != nil {
		return errors.NewDownloadError("failed to finish writing the downloaded file", err)
	}
	return nil
}

// resumeValidator returns the If-Range value for a full response, or "" when
// the response cannot be resumed safely. Per RFC 9110 section 13.1.5 a weak
// ETag must not be used, and a Last-Modified date only when it is a strong
// validator (at least a minute older than the response's Date).
func resumeValidator(resp *http.Response) string {
	if resp.Uncompressed {
		// The transport decoded a gzip body; byte offsets in the .part file
		// do not refer to the representation the server would range over.
		return ""
	}
	if etag := resp.Header.Get("ETag"); etag != "" {
		if strings.HasPrefix(etag, "W/") || !strings.HasPrefix(etag, "\"") {
			return ""
		}
		return etag
	}
	lastModified := resp.Header.Get("Last-Modified")
	modified, err := http.ParseTime(lastModified)
	if err != nil {
		return ""
	}
	date, err := http.ParseTime(resp.Header.Get("Date"))
	if err != nil || date.Sub(modified) < time.Minute {
		return ""
	}
	return lastModified
}

// parseContentRange parses "bytes start-end/total" and returns start and
// total (-1 when the server sent "*").
func parseContentRange(value string) (start, total int64, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(value), "bytes ")
	if !found {
		return 0, 0, false
	}
	span, size, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, false
	}
	first, last, found := strings.Cut(span, "-")
	if !found {
		return 0, 0, false
	}
	start, err := strconv.ParseInt(first, 10, 64)
	if err != nil || start < 0 {
		return 0, 0, false
	}
	end, err := strconv.ParseInt(last, 10, 64)
	if err != nil || end < start {
		return 0, 0, false
	}
	total = -1
	if size != "*" {
		total, err = strconv.ParseInt(size, 10, 64)
		if err != nil || total <= end {
			return 0, 0, false
		}
	}
	return start, total, true
}

// GetBytes fetches url and returns its body, failing if the status is not 200
// or the body is larger than maxBytes. Transient failures are retried.
func (d *Downloader) GetBytes(url string, maxBytes int64) ([]byte, error) {
	d.logger.Debug("Fetching: %s", url)

	var data []byte
	err := d.withRetries(url, func(ctx context.Context, attempt int) error {
		resp, stop, err := d.get(ctx, url, nil)
		if err != nil {
			return err
		}
		defer stop()
		defer resp.Body.Close()

		if maxBytes >= 0 && resp.ContentLength > maxBytes {
			return errors.NewDownloadError(
				fmt.Sprintf("response from %s is %d bytes, larger than the %d byte limit", url, resp.ContentLength, maxBytes), nil)
		}

		body := &readErrRecorder{r: resp.Body}
		reader := io.Reader(body)
		if maxBytes >= 0 {
			reader = io.LimitReader(body, maxBytes+1)
		}
		buf, err := io.ReadAll(reader)
		if err != nil {
			return &retryableError{err: errors.NewDownloadError("failed to read response body", readCause(err))}
		}
		if maxBytes >= 0 && int64(len(buf)) > maxBytes {
			return errors.NewDownloadError(
				fmt.Sprintf("response from %s exceeds the %d byte limit", url, maxBytes), nil)
		}
		data = buf
		return nil
	})
	if err != nil {
		return nil, err
	}
	return data, nil
}

// GetHTML returns the body of a successful GET. Establishing the response is
// retried on transient failures; the caller must close the returned body.
func (d *Downloader) GetHTML(url string) (io.ReadCloser, error) {
	d.logger.Debug("Fetching HTML from: %s", url)

	var body io.ReadCloser
	err := d.withRetries(url, func(ctx context.Context, attempt int) error {
		resp, stop, err := d.get(ctx, url, nil)
		if err != nil {
			return err
		}
		body = &stopOnClose{ReadCloser: resp.Body, stop: stop}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return body, nil
}

// withRetries runs fn up to maxAttempts times while it returns a
// retryableError, backing off between attempts. Cancellation of
// process.Context() stops the loop immediately.
func (d *Downloader) withRetries(url string, fn func(ctx context.Context, attempt int) error) error {
	parent := process.Context()
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := parent.Err(); err != nil {
			return errors.NewDownloadError("download cancelled", err)
		}

		err := fn(parent, attempt)
		if err == nil {
			return nil
		}
		if parentErr := parent.Err(); parentErr != nil {
			return errors.NewDownloadError("download cancelled", parentErr)
		}

		var retryable *retryableError
		if !stderrors.As(err, &retryable) {
			return err
		}
		lastErr = retryable.err
		if attempt == maxAttempts {
			break
		}

		delay := d.retryBaseDelay << (attempt - 1)
		if retryable.retryAfter > delay {
			delay = retryable.retryAfter
		}
		d.logger.Debug("Request to %s failed (attempt %d/%d), retrying in %s: %v", url, attempt, maxAttempts, delay, lastErr)

		timer := time.NewTimer(delay)
		select {
		case <-parent.Done():
			timer.Stop()
			return errors.NewDownloadError("download cancelled", parent.Err())
		case <-timer.C:
		}
	}
	return lastErr
}

// get performs one GET with the extra request headers and returns a 200
// response, or a 206 response when header asks for a Range. The response body is
// guarded by an idle watchdog; the returned stop function releases it and
// must be called once the body is no longer read. Network errors, 5xx and 429
// responses are returned as retryableError.
func (d *Downloader) get(parent context.Context, url string, header http.Header) (*http.Response, func(), error) {
	ctx, cancel := context.WithCancel(parent)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		cancel()
		return nil, nil, errors.NewDownloadError("failed to create HTTP request", err)
	}
	for key, values := range header {
		req.Header[key] = values
	}
	ranged := req.Header.Get("Range") != ""

	resp, err := d.client.Do(req)
	if err != nil {
		cancel()
		return nil, nil, &retryableError{err: errors.NewDownloadError("failed to make HTTP request", err)}
	}

	if resp.StatusCode != http.StatusOK && !(ranged && resp.StatusCode == http.StatusPartialContent) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		cancel()
		if ranged && resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			return nil, nil, &retryableError{err: errors.NewDownloadError("failed to resume download: "+resp.Status, nil), restart: true}
		}
		statusErr := errors.NewDownloadError("HTTP request failed with status: "+resp.Status, nil)
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return nil, nil, &retryableError{err: statusErr, retryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
		}
		return nil, nil, statusErr
	}

	watched := &idleReader{body: resp.Body, timeout: d.idleTimeout, cancel: cancel}
	watched.timer = time.AfterFunc(d.idleTimeout, watched.expire)
	resp.Body = watched
	stop := func() {
		watched.timer.Stop()
		cancel()
	}
	return resp, stop, nil
}

func parseRetryAfter(value string) time.Duration {
	seconds, err := strconv.Atoi(value)
	if err != nil || seconds <= 0 {
		return 0
	}
	delay := time.Duration(seconds) * time.Second
	if delay > maxRetryAfter {
		delay = maxRetryAfter
	}
	return delay
}

// idleReader cancels the request when no data arrives for timeout. Each
// successful read pushes the deadline out again.
type idleReader struct {
	body    io.ReadCloser
	timeout time.Duration
	cancel  context.CancelFunc
	timer   *time.Timer

	mu      sync.Mutex
	stalled bool
}

func (r *idleReader) expire() {
	r.mu.Lock()
	r.stalled = true
	r.mu.Unlock()
	r.cancel()
}

func (r *idleReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	if n > 0 {
		r.timer.Reset(r.timeout)
	}
	if err != nil && err != io.EOF {
		r.mu.Lock()
		stalled := r.stalled
		r.mu.Unlock()
		if stalled {
			err = fmt.Errorf("%w (%s): %v", errStalled, r.timeout, err)
		}
	}
	return n, err
}

func (r *idleReader) Close() error {
	r.timer.Stop()
	return r.body.Close()
}

// readErrRecorder remembers the last non-EOF error from the underlying
// reader so copy failures can be attributed to the network or the disk.
type readErrRecorder struct {
	r   io.Reader
	err error
}

func (r *readErrRecorder) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

func readCause(err error) error {
	if stderrors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("connection closed before the full body was received: %w", err)
	}
	return err
}

// stopOnClose releases the idle watchdog and request context on Close.
type stopOnClose struct {
	io.ReadCloser
	stop func()
}

func (s *stopOnClose) Close() error {
	err := s.ReadCloser.Close()
	s.stop()
	return err
}
