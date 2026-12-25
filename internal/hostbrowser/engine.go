// Package hostbrowser owns the local browser. Plugins select an engine by
// name. They cannot supply a URL, executable, launch options or a profile.
package hostbrowser

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/hostproxy"
)

const version = "159.0-beta.48"
const macBinary = "Camoucat.app/Contents/MacOS/camoucat"

// These pins cover the concatenation of the three byte ranges, including
// the original ZIP directory. Derive them ONLY from the complete GitHub
// release asset after checking its upstream SHA-256, never via the network
// during installation. All offsets are exclusive at the right edge.
type release struct {
	target, binary                              string
	fonts, afterFonts, addons, directory, total int64
	digest, tree                                string
}

var releases = map[string]release{
	"darwin/arm64": {
		"mac.arm64", macBinary, 126657130, 1271094830, 1303171841, 1329081020, 1329434980,
		"9ae0fc8dc6b57c402eeb8cbe36e17f0db203b0e99403cce2ce96eba25edcdc55",
		"a951f0a1526011d668383bdf3d83de8d2a0b420af2f9f127bd2c3f7b4f1f3540",
	},
	"darwin/amd64": {
		"mac.x86_64", macBinary, 134693259, 1279130959, 1311213245, 1337122424, 1337476384,
		"4705fc3f1d07c42877548b6d1f6a3d5f51063e4ed1a032ea657da9c45d8aae69",
		"9bc0bc8d1b05a4a2b2094ef0ba091952a9990d6b57bb959e2547f19b19b43424",
	},
	"windows/amd64": {
		"win.x86_64", "camoucat.exe", 58414151, 1202803403, 1328066585, 1353975476, 1354248940,
		"5f61882f05fbddf45c815945d629831c61b28eb38e18b0ba71265f8ac782edfc",
		"6c557ad3ef4653b2190b4a8433497a564ddbfadfd7a549486e44a226872ac713",
	},
	"linux/arm64": {
		"lin.arm64", "camoucat", 45005928, 1190086173, 1305527157, 1331436048, 1331711768,
		"77a452d1f631e0b58b4343a05c1985d9eebdff279d0c2724d1530015220fc6e5",
		"c8fbb089a858b36534b4d9da6a4e58e335efdf8e7e10eb1a836855941f2b846b",
	},
	"linux/amd64": {
		"lin.x86_64", "camoucat", 44835429, 1189915674, 1313052898, 1338961789, 1339237509,
		"f8b03e298ffec2a715f9a7520254e9cdb2de4d742683b6fb88ac182a69007062",
		"4f93675d158da1be6f2a08aca04bd5d6f99423b38a660a8e9bb2f736a24e3dea",
	},
}

type segment struct{ start, end int64 }

func (r release) segments() [3]segment {
	return [3]segment{{0, r.fonts}, {r.afterFonts, r.addons}, {r.directory, r.total}}
}
func (r release) downloadSize() int64 {
	return r.fonts + (r.addons - r.afterFonts) + (r.total - r.directory)
}

func redirect(req *http.Request, via []*http.Request) error {
	u := req.URL
	if len(via) > 4 || u.Scheme != "https" || u.User != nil || (u.Host != "github.com" && u.Host != "release-assets.githubusercontent.com") {
		return errors.New("unexpected browser asset redirect")
	}
	return nil
}

// Installation follows the plugin market and the host system proxy. No
// running environment, browsing credentials or browsing traffic on this route.
func ensureEngine(ctx context.Context, dir string, progress func(int64, int64)) (string, error) {
	r, ok := releases[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return "", errors.New("browser unavailable")
	}
	tr := hostproxy.NewTransport()
	defer tr.CloseIdleConnections()
	return r.install(ctx, dir, &http.Client{Transport: tr, CheckRedirect: redirect, Timeout: 30 * time.Minute}, progress)
}

func (r release) install(ctx context.Context, dir string, client *http.Client, progress func(int64, int64)) (string, error) {
	dest := filepath.Join(dir, version+"-"+r.target)
	binary := filepath.Join(dest, filepath.FromSlash(r.binary))
	// Different profiles can launch simultaneously and share one engine.
	// Only the lock holder can clear an interrupted download or publish it.
	control := filepath.Join(dir, "."+version+"-"+r.target)
	if err := os.MkdirAll(control, 0700); err != nil {
		return "", err
	}
	lock, err := desktopclient.OpenControllerLock(control, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	for {
		err = desktopclient.LockController(lock)
		if err == nil {
			break
		}
		if !desktopclient.ControllerLockContended(err) {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	defer desktopclient.UnlockController(lock)
	stage := filepath.Join(control, "staging")
	if err = os.RemoveAll(stage); err != nil {
		return "", err
	}
	if r.installed(ctx, dest, binary) {
		return binary, nil
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	if err = os.Mkdir(stage, 0700); err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	f, err := os.CreateTemp(stage, "archive-")
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err = r.fetch(ctx, client, f, progress); err != nil {
		return "", err
	}
	unpack := filepath.Join(stage, "engine")
	if err = r.extract(ctx, f, unpack); err != nil {
		return "", err
	}
	if digest, e := treeDigest(ctx, unpack); e != nil || digest != r.tree {
		return "", errors.New("invalid extracted browser")
	}
	if err = os.WriteFile(filepath.Join(unpack, ".installed"), []byte(r.digest), 0600); err != nil {
		return "", err
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	// Keep the old copy in place until a complete replacement is ready.
	previous := filepath.Join(stage, "previous")
	if err = os.Rename(dest, previous); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if err = os.Rename(unpack, dest); err != nil {
		_ = os.Rename(previous, dest)
		return "", err
	}
	return binary, nil
}

func (r release) installed(ctx context.Context, dir, binary string) bool {
	marker, err := os.ReadFile(filepath.Join(dir, ".installed"))
	if err != nil || string(marker) != r.digest {
		return false
	}
	info, err := os.Lstat(binary)
	if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0100 == 0 {
		return false
	}
	digest, err := treeDigest(ctx, dir)
	return err == nil && digest == r.tree
}

func (r release) fetch(ctx context.Context, client *http.Client, out io.Writer, progress func(int64, int64)) error {
	source := "https://github.com/daijro/camoucat/releases/download/v" + version + "/camoucat-" + version + "-" + r.target + ".zip"
	h := sha256.New()
	w := io.MultiWriter(h, out)
	var received int64
	total := r.downloadSize()
	progress(0, total)
	previous := time.Now()
	buf := make([]byte, 128<<10)
	for _, s := range r.segments() {
		req, err := http.NewRequestWithContext(ctx, "GET", source, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", s.start, s.end-1))
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		err = func() error {
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", s.start, s.end-1, r.total) {
				return errors.New("missing required ZIP range")
			}
			for remaining := s.end - s.start; remaining > 0; {
				n, err := io.ReadFull(resp.Body, buf[:min(int64(len(buf)), remaining)])
				if err != nil {
					return err
				}
				if _, err = w.Write(buf[:n]); err != nil {
					return err
				}
				received += int64(n)
				remaining -= int64(n)
				if time.Since(previous) > 150*time.Millisecond {
					progress(received, total)
					previous = time.Now()
				}
			}
			return nil
		}()
		if err != nil {
			return err
		}
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != r.digest {
		return errors.New("browser checksum mismatch")
	}
	progress(total, total)
	return nil
}

// ZIP offsets refer to the original archive. Map them to compact storage,
// including reads that straddle skipped entries, without allocating a 1.3 GB
// sparse file (on Windows the gaps could cost actual disk space).
type compactZIP struct {
	release
	data io.ReaderAt
}

func (z compactZIP) ReadAt(b []byte, off int64) (int, error) {
	if off < 0 || off >= z.total {
		return 0, io.EOF
	}
	n := int(min(int64(len(b)), z.total-off))
	clear(b[:n])
	var base int64
	for _, s := range z.segments() {
		start, end := max(s.start, off), min(s.end, off+int64(n))
		if start < end {
			if _, err := z.data.ReadAt(b[start-off:end-off], base+start-s.start); err != nil {
				return 0, err
			}
		}
		base += s.end - s.start
	}
	if n < len(b) {
		return n, io.EOF
	}
	return n, nil
}

func (r release) extract(ctx context.Context, f io.ReaderAt, dir string) error {
	reader, err := zip.NewReader(compactZIP{r, f}, r.total)
	if err != nil {
		return err
	}
	var found bool
	for _, file := range reader.File {
		if err = ctx.Err(); err != nil {
			return err
		}
		name := file.Name
		resource := strings.TrimPrefix(name, "Camoucat.app/Contents/Resources/")
		if file.FileInfo().IsDir() || strings.HasPrefix(resource, "fonts/") || strings.HasPrefix(resource, "addons/") {
			continue
		}
		rel, err := filepath.Localize(name)
		if err != nil || !fs.ValidPath(name) || !file.Mode().IsRegular() {
			return errors.New("invalid browser file")
		}
		path := filepath.Join(dir, rel)
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		if err = extractFile(file, path); err != nil {
			return err
		}
		if name == r.binary && file.UncompressedSize64 > 0 {
			found = true
		}
	}
	if !found {
		return errors.New("missing browser executable")
	}
	return nil
}
func extractFile(file *zip.File, path string) error {
	from, err := file.Open()
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600|file.Mode()&0100)
	if err != nil {
		return err
	}
	_, err = io.Copy(to, from)
	closeErr := to.Close()
	if err != nil {
		return err
	}
	return closeErr
}

// A cache marker cannot vouch for an executable or its libraries. Hash their
// paths and complete contents in lexical order, including unexpected files.
// ZIP paths use forward slashes on every platform.
func treeDigest(ctx context.Context, dir string) (string, error) {
	h := sha256.New()
	buf := make([]byte, 128<<10)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return errors.New("unexpected browser file")
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if rel == ".installed" {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%d %s\x00", info.Size(), filepath.ToSlash(rel))
		_, err = io.CopyBuffer(h, struct{ io.Reader }{f}, buf)
		return err
	})
	return fmt.Sprintf("%x", h.Sum(nil)), err
}
