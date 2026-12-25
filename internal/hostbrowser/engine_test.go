package hostbrowser

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type rangeServer struct {
	t        *testing.T
	data     []byte
	reader   io.ReaderAt
	size     int64
	requests int
}

func (r *rangeServer) RoundTrip(req *http.Request) (*http.Response, error) {
	r.requests++
	var start, end int64
	if req.URL.Host != "github.com" || req.URL.Scheme != "https" || req.Header.Get("Accept-Encoding") != "identity" {
		r.t.Errorf("unexpected download %s", req.URL)
	}
	if _, err := fmt.Sscanf(req.Header.Get("Range"), "bytes=%d-%d", &start, &end); err != nil {
		return nil, err
	}
	content := io.NewSectionReader(r.reader, start, end-start+1)
	h := http.Header{"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", start, end, r.size)}, "Content-Length": {strconv.FormatInt(content.Size(), 10)}}
	return &http.Response{StatusCode: 206, Body: io.NopCloser(content), ContentLength: content.Size(), Header: h}, nil
}

func tinyArchive(t *testing.T, name string) (release, *rangeServer) {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	offsets := []int64{}
	for _, entry := range []string{name, "fonts/big.ttf", "omni.ja", "addons/big.xpi"} {
		if err := z.Flush(); err != nil {
			t.Fatal(err)
		}
		h := &zip.FileHeader{Name: entry}
		h.SetMode(0755)
		w, err := z.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if err = z.Flush(); err != nil {
			t.Fatal(err)
		}
		offsets = append(offsets, int64(buf.Len()-30-len(entry)))
		if _, err = io.WriteString(w, "content of "+entry); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	dir := int64(bytes.Index(data, []byte("PK\x01\x02")))
	r := release{"lin.x86_64", name, offsets[1], offsets[2], offsets[3], dir, int64(len(data)), "", ""}
	hash := sha256.New()
	for _, part := range r.segments() {
		hash.Write(data[part.start:part.end])
	}
	r.digest = fmt.Sprintf("%x", hash.Sum(nil))
	hash.Reset()
	for _, n := range []string{name, "omni.ja"} {
		v := "content of " + n
		fmt.Fprintf(hash, "%d %s\x00%s", len(v), n, v)
	}
	r.tree = fmt.Sprintf("%x", hash.Sum(nil))
	return r, &rangeServer{t: t, data: data, reader: bytes.NewReader(data), size: int64(len(data))}
}

func TestEngineFetchesOnlyRequiredRangesAndReusesVerifiedInstall(t *testing.T) {
	r, src := tinyArchive(t, "camoucat")
	dir := t.TempDir()
	cl := &http.Client{Transport: src}
	var done, total int64
	progress := func(n, all int64) { done, total = n, all }
	path, err := r.install(context.Background(), dir, cl, progress)
	if err != nil {
		t.Fatal(err)
	}
	if src.requests != 3 || done != total || done == 0 || done >= int64(len(src.data)) {
		t.Fatalf("downloaded %d of %d, requests %d", done, total, src.requests)
	}
	for _, name := range []string{"camoucat", "omni.ja"} {
		got, err := os.ReadFile(filepath.Join(filepath.Dir(path), name))
		if err != nil || string(got) != "content of "+name {
			t.Fatalf("incomplete install %s: %q %v", name, got, err)
		}
	}
	for _, name := range []string{"fonts", "addons"} {
		if _, err := os.Stat(filepath.Join(filepath.Dir(path), name)); !os.IsNotExist(err) {
			t.Fatalf("unexpected %s", name)
		}
	}
	again, err := r.install(context.Background(), dir, cl, progress)
	if err != nil || again != path || src.requests != 3 {
		t.Fatalf("cache miss %q, %v", again, err)
	}
}

func TestEngineInvalidArchiveNeverPublishes(t *testing.T) {
	for _, name := range []string{"camoucat", "../escape"} {
		r, src := tinyArchive(t, name)
		if name == "camoucat" {
			src.data[42] ^= 1
		}
		dir := t.TempDir()
		if _, err := r.install(context.Background(), dir, &http.Client{Transport: src}, func(int64, int64) {}); err == nil {
			t.Fatal("invalid install")
		}
		checkStagingCleared(t, dir)
	}
}
func TestEngineRejectsUnreviewedRedirects(t *testing.T) {
	for _, u := range []string{"http://github.com/a", "https://release-assets.githubusercontent.com.attacker.invalid/", "https://github.com:8443/", "https://user@github.com/a", "file:///tmp/a"} {
		req, _ := http.NewRequest("GET", u, nil)
		if redirect(req, nil) == nil {
			t.Error("allowed", u)
		}
	}
}

func TestPinnedBuilds(t *testing.T) {
	for _, target := range []string{"darwin/arm64", "darwin/amd64", "linux/arm64", "linux/amd64", "windows/amd64"} {
		r := releases[target]
		if r.total < 1<<30 || r.downloadSize() > 180<<20 || r.downloadSize() < 100<<20 || len(r.digest) != 64 || len(r.tree) != 64 || strings.Trim(r.digest+r.tree, "0123456789abcdef") != "" {
			t.Error(target, "incomplete pin")
		}
	}
}

func TestEngineUsesHostBeforeBrowserNetworkIsAvailable(t *testing.T) {
	used := make(chan string, 2)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		used <- req.Method + " " + req.Host
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	_, err := ensureEngine(t.Context(), t.TempDir(), func(int64, int64) {})
	if err == nil {
		t.Fatal("server denied download")
	}
	select {
	case request := <-used:
		if request != "CONNECT github.com:443" {
			t.Error(request)
		}
	default:
		t.Fatal("did not use the host HTTPS proxy")
	}
}

type interruptedFetch struct {
	cancel context.CancelFunc
	source *rangeServer
}

func (i interruptedFetch) RoundTrip(req *http.Request) (*http.Response, error) {
	if i.source.requests == 1 {
		i.cancel()
		return nil, req.Context().Err()
	}
	return i.source.RoundTrip(req)
}
func TestInterruptedEngineInstallRetriesCleanly(t *testing.T) {
	r, server := tinyArchive(t, "camoucat")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dir := t.TempDir()
	noop := func(int64, int64) {}
	if _, err := r.install(ctx, dir, &http.Client{Transport: interruptedFetch{cancel, server}}, noop); err == nil || ctx.Err() == nil {
		t.Fatal("expected cancellation after first range")
	}
	checkStagingCleared(t, dir)
	if _, err := r.install(t.Context(), dir, &http.Client{Transport: server}, noop); err != nil {
		t.Fatal(err)
	}
}

func TestEngineRepairsMissingFilesWithoutTouchingOtherVersions(t *testing.T) {
	r, src := tinyArchive(t, "camoucat")
	dir := t.TempDir()
	install := func() string {
		path, err := r.install(t.Context(), dir, &http.Client{Transport: src}, func(int64, int64) {})
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	binary := install()
	keep := filepath.Join(dir, "other")
	if err := os.WriteFile(keep, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{binary, filepath.Join(filepath.Dir(binary), "omni.ja")} {
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		install()
		if _, err := os.Stat(target); err != nil {
			t.Fatal("missing after repair", err)
		}
	}
	if err := os.WriteFile(binary, bytes.Repeat([]byte("!"), len("content of camoucat")), 0700); err != nil {
		t.Fatal(err)
	}
	install()
	if b, err := os.ReadFile(binary); err != nil || string(b) != "content of camoucat" {
		t.Fatal("tampered engine reused")
	}
	if b, err := os.ReadFile(keep); err != nil || string(b) != "keep" {
		t.Fatal("unrelated file changed")
	}
}

func checkStagingCleared(t *testing.T, dir string) {
	t.Helper()
	_ = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if path != dir && (!entry.IsDir() && entry.Name() != "control.lock" || entry.IsDir() && entry.Name() == "staging") {
			t.Errorf("partial download left behind %s", path)
		}
		return nil
	})
}

func TestConcurrentEngineInstallRecoversInterruptedStaging(t *testing.T) {
	r, source := tinyArchive(t, "camoucat")
	dir := t.TempDir()
	abandoned := filepath.Join(dir, "."+version+"-"+r.target, "staging", "archive-old")
	if err := os.MkdirAll(filepath.Dir(abandoned), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abandoned, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := r.install(t.Context(), dir, &http.Client{Transport: source}, func(int64, int64) {})
			results <- err
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if source.requests != 3 {
		t.Fatalf("expected one download, got %d range requests", source.requests)
	}
	if _, err := os.Stat(abandoned); !os.IsNotExist(err) {
		t.Fatal("stale staging not reclaimed")
	}
}
