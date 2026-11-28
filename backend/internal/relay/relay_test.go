package relay

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSanitizeFileName(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"model.safetensors", "model.safetensors"},
		{"a/b/c.txt", "c.txt"},
		{`..\..\evil.bin`, "evil.bin"},
		{`..`, "download"},
		{`.`, "download"},
		{"", "download"},
		{"a<b>c:d\"e|f?g*h", "a_b_c_d_e_f_g_h"},
		{"ctrl\x00\x1fchar", "ctrl__char"},
		{"  spaces and dots...  ", "spaces and dots"},
		{"模型 v1.safetensors", "模型 v1.safetensors"},
		{strings.Repeat("字", 300), strings.Repeat("字", 66)}, // 200 bytes / 3
	}
	for _, c := range cases {
		if got := SanitizeFileName(c.in); got != c.want {
			t.Errorf("SanitizeFileName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestParseContentDisposition(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"", ""},
		{`attachment; filename="report.pdf"`, "report.pdf"},
		{"attachment; filename=plain.txt", "plain.txt"},
		{"attachment; filename*=UTF-8''%E6%A8%A1%E5%9E%8B.bin", "模型.bin"},
		{`attachment; filename="fallback.bin"; filename*=UTF-8''%E4%BC%98%E5%85%88.bin`, "优先.bin"},
		{"inline", ""},
	}
	for _, c := range cases {
		if got := parseContentDisposition(c.in); got != c.want {
			t.Errorf("parseContentDisposition(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestPickFileNamePriority(t *testing.T) {
	orig, _ := url.Parse("https://h.example.com/path/from-url.bin?x=1")
	final, _ := url.Parse("https://cdn.example.com/final-name.bin")
	if got, _ := pickFileName("", `attachment; filename="cd.bin"`, orig, final); got != "cd.bin" {
		t.Errorf("Content-Disposition should win, got %q", got)
	}
	if got, original := pickFileName("typed.bin", `attachment; filename="cd.bin"`, orig, final); got != "typed.bin" || original != "typed.bin" {
		t.Errorf("explicit name should win, got %q / %q", got, original)
	}
	if got, _ := pickFileName("", "", orig, final); got != "from-url.bin" {
		t.Errorf("original URL path should win over final, got %q", got)
	}
	if got, _ := pickFileName("", "", nil, final); got != "final-name.bin" {
		t.Errorf("final URL should be used when original has no path, got %q", got)
	}
	if got, _ := pickFileName("", "", nil, nil); got != "download" {
		t.Errorf("fallback expected, got %q", got)
	}
}

func TestBaseNameOfPart(t *testing.T) {
	if b, ok := baseNameOfPart("model.bin.part0007"); !ok || b != "model.bin" {
		t.Errorf("got %q %v", b, ok)
	}
	if _, ok := baseNameOfPart("model.part0007.bin"); ok {
		t.Errorf("suffix must be at the end")
	}
	if _, ok := baseNameOfPart("model.bin.part7"); ok {
		t.Errorf("suffix needs exactly 4 digits")
	}
	if _, ok := baseNameOfPart("model.bin.part00x7"); ok {
		t.Errorf("suffix digits must be numeric")
	}
	if n := partIndexOfPart("model.bin.part0042"); n != 42 {
		t.Errorf("index = %d", n)
	}
}

func TestCheckPublicIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "::1", "0.0.0.0", "10.1.2.3", "172.16.5.6", "192.168.1.1",
		"169.254.169.254", "fe80::1", "fc00::1", "224.0.0.1", "100.64.0.1", "100.101.0.1",
		"255.255.255.255", "::ffff:127.0.0.1",
	}
	for _, s := range blocked {
		var blockedErr *blockedAddressError
		if err := checkPublicIP(net.ParseIP(s)); !errors.As(err, &blockedErr) {
			t.Errorf("%s should be blocked, got %v", s, err)
		}
	}
	allowed := []string{"8.8.8.8", "1.1.1.1", "100.63.0.1", "100.128.0.1", "2606:4700::1111", "172.32.0.1"}
	for _, s := range allowed {
		if err := checkPublicIP(net.ParseIP(s)); err != nil {
			t.Errorf("%s should be allowed, got %v", s, err)
		}
	}
}

func TestValidateURL(t *testing.T) {
	ctx := context.Background()
	bad := []string{
		"file:///etc/passwd", "ftp://x.example.com/a", "http:///nohost",
		"https://user:pass@h.example.com/a",
	}
	for _, s := range bad {
		u, err := url.Parse(s)
		if err != nil {
			t.Fatalf("parse %q: %v", s, err)
		}
		if err := ValidateURL(ctx, u); err == nil {
			t.Errorf("%s should be rejected", s)
		}
	}
	// Address policy is enforced at dial time, not here (see TestClientDialBlocksPrivate).
	for _, s := range []string{"https://8.8.8.8/a", "http://1.1.1.1:8080/x", "http://localhost/a"} {
		u, _ := url.Parse(s)
		if err := ValidateURL(ctx, u); err != nil {
			t.Errorf("%s should pass shape validation, got %v", s, err)
		}
	}
}

// TestClientDialBlocksPrivate proves the SSRF guard sits in the dialer: a
// loopback test server is unreachable through the real client, and the failure
// is classified as non-retryable.
func TestClientDialBlocksPrivate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	client := NewClient()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	_, err := client.Do(req)
	if err == nil {
		t.Fatalf("loopback must be blocked by the dialer")
	}
	classified := transportError(context.Background(), err)
	if isRetryable(classified) {
		t.Fatalf("blocked address must not be retryable: %v", classified)
	}
	var re *Error
	if !errors.As(classified, &re) || re.Status != http.StatusBadRequest {
		t.Fatalf("blocked address should surface as 400, got %v", classified)
	}
	if !strings.Contains(classified.Error(), "不允许访问") {
		t.Fatalf("error should name the policy, got %v", classified)
	}
}

func TestSuggestChunk(t *testing.T) {
	gb := int64(1 << 30)
	// todo.md section 8 example: 20 GB free, 1 GB reserve, 50% -> 9.5 GB.
	if got := suggestChunk(20*gb, 1*gb, 0.5, 80*gb); got != int64(9.5*float64(gb)) {
		t.Errorf("suggestChunk = %d, want %d", got, int64(9.5*float64(gb)))
	}
	// Never above the file size.
	if got := suggestChunk(20*gb, 1*gb, 0.5, 100<<20); got != 100<<20 {
		t.Errorf("chunk must cap at file size, got %d", got)
	}
	// Floor at MinChunk when space is tight but the file is larger.
	if got := suggestChunk(100<<20, 0, 0.5, 10*gb); got != MinChunk {
		t.Errorf("chunk must floor at MinChunk, got %d", got)
	}
	// Nothing usable.
	if got := suggestChunk(1*gb, 2*gb, 0.5, 10*gb); got != 0 {
		t.Errorf("expected 0 when reserve exceeds free space, got %d", got)
	}
}

func TestTotalPartsAndRanges(t *testing.T) {
	if totalParts(10<<20, 3<<20) != 4 {
		t.Errorf("10 MB / 3 MB = 4 parts")
	}
	task := &Task{Size: 10 << 20, Chunk: 3 << 20, Total: 4}
	if s, e := task.PartRange(4); s != 9<<20 || e != 10<<20-1 {
		t.Errorf("last part range = %d-%d, want %d-%d", s, e, 9<<20, 10<<20-1)
	}
	if task.PartLen(4) != 1<<20 {
		t.Errorf("last part len = %d, want %d", task.PartLen(4), 1<<20)
	}
	if s, e := task.PartRange(1); s != 0 || e != 3<<20-1 {
		t.Errorf("first part range = %d-%d", s, e)
	}
}

func TestContentRangeParsing(t *testing.T) {
	if total, ok := parseContentRangeTotal("bytes 0-0/12345"); !ok || total != 12345 {
		t.Errorf("total = %d %v", total, ok)
	}
	if _, ok := parseContentRangeTotal("bytes 0-0/*"); ok {
		t.Errorf("unknown total must not parse")
	}
	if err := checkContentRange("bytes 5-9/100", 5, 9, 100); err != nil {
		t.Errorf("matching range rejected: %v", err)
	}
	if err := checkContentRange("bytes 5-9/101", 5, 9, 100); err == nil || isRetryable(err) {
		t.Errorf("changed total must be a fatal error, got %v", err)
	}
	if err := checkContentRange("bytes 4-9/100", 5, 9, 100); err == nil || !isRetryable(err) {
		t.Errorf("mismatched start must be retryable, got %v", err)
	}
}

func TestCheckValidators(t *testing.T) {
	etag := `"v1"`
	lm := "Wed, 25 Nov 2026 10:00:00 GMT"
	h := http.Header{}
	h.Set("ETag", `"v1"`)
	h.Set("Last-Modified", lm)
	if err := (&Task{ETag: &etag}).checkValidators(h); err != nil {
		t.Errorf("same etag rejected: %v", err)
	}
	h.Set("ETag", `"v2"`)
	if err := (&Task{ETag: &etag}).checkValidators(h); err == nil {
		t.Errorf("changed etag must be rejected")
	}
	// Without a recorded ETag, Last-Modified is the fallback.
	h.Set("Last-Modified", "Thu, 26 Nov 2026 10:00:00 GMT")
	if err := (&Task{LastModified: &lm}).checkValidators(h); err == nil {
		t.Errorf("changed Last-Modified must be rejected")
	}
	// No validators recorded: only the size check applies elsewhere.
	if err := (&Task{}).checkValidators(h); err != nil {
		t.Errorf("no validators must accept anything: %v", err)
	}
}

func TestValidateManifest(t *testing.T) {
	h := "3b7f1c9e2a5d8046f1e2c3d4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c9d0e1f2a3b4"
	ok := &Manifest{Version: 1, Size: 10 << 20, Chunk: 3 << 20, Total: 4, Hashes: []*string{&h, &h, &h, &h}}
	if err := validateManifest(ok); err != nil {
		t.Errorf("valid manifest rejected: %v", err)
	}
	badVersion := *ok
	badVersion.Version = 2
	if err := validateManifest(&badVersion); err == nil {
		t.Errorf("unknown version must fail")
	}
	badTotal := *ok
	badTotal.Total = 3
	if err := validateManifest(&badTotal); err == nil {
		t.Errorf("size/chunk/total mismatch must fail")
	}
	badHashes := *ok
	badHashes.Hashes = []*string{&h}
	if err := validateManifest(&badHashes); err == nil {
		t.Errorf("hashes length mismatch must fail")
	}
	// A manifest copied before the task finished has nulls: merging with it
	// would skip the check for those parts while counting them as verified.
	incomplete := *ok
	incomplete.Hashes = []*string{&h, nil, &h, &h}
	if err := validateManifest(&incomplete); err == nil {
		t.Errorf("a null hash must fail")
	}
	// chunk*(total-1) must not be allowed to overflow.
	huge := &Manifest{Version: 1, Size: 1 << 40, Chunk: 1 << 62, Total: 8, Hashes: []*string{&h, &h, &h, &h, &h, &h, &h, &h}}
	if err := validateManifest(huge); err == nil {
		t.Errorf("overflowing chunk*total must fail")
	}
	if totalParts(1<<62, 64<<20) != maxTotalParts+1 {
		t.Errorf("a size that cannot be split within the part cap must report %d", maxTotalParts+1)
	}
	if totalParts(10<<20, 3<<20) != 4 || totalParts(12<<20, 3<<20) != 4 {
		t.Errorf("totalParts must still round up")
	}
}

func TestUpstreamStatusErrorClasses(t *testing.T) {
	for _, status := range []int{408, 425, 429, 500, 502, 503, 504, 416} {
		if err := upstreamStatusError(status); !isRetryable(err) {
			t.Errorf("%d should be retryable", status)
		}
	}
	for _, status := range []int{400, 401, 403, 404, 410} {
		if err := upstreamStatusError(status); isRetryable(err) {
			t.Errorf("%d must not be retried", status)
		}
	}
	var re *Error
	if err := upstreamStatusError(403); !errors.As(err, &re) || re.Status != 422 {
		t.Errorf("403 should surface as 422, got %v", err)
	}
}

func TestTransportErrorRedactsURL(t *testing.T) {
	bg := context.Background()
	ue := &url.Error{Op: "Get", URL: "https://h.example.com/f?token=SECRET", Err: errors.New("boom")}
	err := transportError(bg, ue)
	if !isRetryable(err) {
		t.Errorf("network failures are retryable")
	}
	if strings.Contains(err.Error(), "SECRET") {
		t.Errorf("signed query leaked into error: %v", err)
	}
	// A dial timeout carries context.DeadlineExceeded in its chain but the
	// request context is still alive: it must be retryable, not a cancellation.
	dialTimeout := &url.Error{Op: "Get", URL: "https://h.example.com/", Err: fmt.Errorf("dial: %w", context.DeadlineExceeded)}
	if err := transportError(bg, dialTimeout); !isRetryable(err) {
		t.Errorf("dial timeout must be retryable, got %v", err)
	}
	canceled, cancel := context.WithCancel(bg)
	cancel()
	if err := transportError(canceled, context.Canceled); isRetryable(err) {
		t.Errorf("cancelled request context must not be retried")
	}
	blocked := &url.Error{Op: "Get", URL: "http://10.0.0.1/", Err: &blockedAddressError{errors.New("blocked")}}
	if err := transportError(bg, blocked); isRetryable(err) {
		t.Errorf("blocked addresses must not be retried")
	}
}

func TestSpeedMeter(t *testing.T) {
	s := newSpeedMeter(time.Second)
	if s.bps() != 0 {
		t.Errorf("no samples -> 0")
	}
	base := time.Now()
	s.samples = []speedSample{{at: base, total: 0}, {at: base.Add(time.Second), total: 100}}
	if got := s.bps(); got != 100 {
		t.Errorf("bps = %d, want 100", got)
	}
	// Stale samples (no activity for a while) read as zero.
	s.samples = []speedSample{{at: base.Add(-time.Hour), total: 0}, {at: base.Add(-time.Hour + time.Second), total: 100}}
	if got := s.bps(); got != 0 {
		t.Errorf("stale samples should read 0, got %d", got)
	}
}

func TestHumanBytes(t *testing.T) {
	cases := map[int64]string{
		0: "0 B", 1023: "1023 B", 1024: "1.0 KB", 1536: "1.5 KB",
		9 * 1024 * 1024: "9.0 MB", int64(9.5 * float64(1<<30)): "9.5 GB",
	}
	for in, want := range cases {
		if got := humanBytes(in); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestRecoverMarksInterruptedDownload(t *testing.T) {
	task := &Task{State: StateDownloading, Current: 2}
	task.recover()
	if task.State != StateError || task.Error == nil {
		t.Errorf("downloading must become error after restart, got %s", task.State)
	}
	keep := &Task{State: StateReady}
	keep.recover()
	if keep.State != StateReady {
		t.Errorf("ready must be untouched")
	}
}
