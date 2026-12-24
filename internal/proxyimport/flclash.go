package proxyimport

import (
	"bytes"
	"context"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/util/ioutil"
	"github.com/ncruces/go-sqlite3/vfs/readervfs"
)

type flClashProfile struct {
	label, url string
}

// Only look up profiles/<id>.yaml files already found by the normal scan.
// The runtime config and arbitrary files don't inherit any subscription.
func flClashProfiles(root string, names []string) map[string]flClashProfile {
	ids := make(map[string]int64)
	for _, name := range names {
		stem, ok := strings.CutSuffix(name, ".yaml")
		if id, err := strconv.ParseInt(stem, 10, 64); ok && err == nil && id > 0 && strconv.FormatInt(id, 10) == stem {
			ids[name] = id
		}
	}
	if len(ids) == 0 {
		return nil
	}
	snapshot := flClashSnapshot(root)
	if len(snapshot) == 0 {
		return nil
	}
	// Give SQLite just this bounded, immutable copy, never the client path.
	key := managedproxy.Token()
	readervfs.Create(key, ioutil.NewSizeReaderAt(bytes.NewReader(snapshot)))
	defer readervfs.Delete(key)
	db, err := sqlite3.Open("file:" + key + "?vfs=reader&mode=ro")
	if err != nil {
		return nil
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	db.SetInterrupt(ctx)
	db.Limit(sqlite3.LIMIT_LENGTH, 1<<20)
	for _, flag := range []sqlite3.DBConfig{sqlite3.DBCONFIG_ENABLE_VIEW, sqlite3.DBCONFIG_TRUSTED_SCHEMA} {
		if _, err := db.Config(flag, false); err != nil {
			return nil
		}
	}
	q, _, err := db.PrepareFlags(`SELECT label, CASE WHEN type='url' THEN url END
        FROM profiles WHERE id=?1 LIMIT 2`, sqlite3.PREPARE_NO_VTAB)
	if err != nil {
		return nil
	}
	defer q.Close()
	result := make(map[string]flClashProfile)
	for name, id := range ids {
		if q.Reset() != nil || q.BindInt64(1, id) != nil {
			return nil
		}
		if !q.Step() {
			continue
		}
		label, remote := strings.TrimSpace(q.ColumnText(0)), strings.TrimSpace(q.ColumnText(1))
		if q.Step() || q.Err() != nil {
			continue
		} // Ambiguous ID or incomplete read.
		// Some clients fall back to the subscription URL as a label.
		if !utf8.ValidString(label) || strings.Contains(label, "://") || strings.ContainsAny(label, "?&=") || strings.IndexFunc(label, unicode.IsControl) >= 0 {
			label = ""
		}
		result[name] = flClashProfile{label, remote}
	}
	return result
}

// A live journal may contain a newer address or an uncommitted change.
// Fall back to the file instead of recovering or checkpointing another app's DB.
func flClashSnapshot(root string) []byte {
	const name = "database.sqlite"
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	defer dir.Close()
	ready := func() bool {
		for _, suffix := range []string{"-wal", "-journal"} {
			f, err := dir.Lstat(name + suffix)
			if !os.IsNotExist(err) && (err != nil || !f.Mode().IsRegular() || f.Size() != 0) {
				return false
			}
		}
		return true
	}
	before, err := dir.Lstat(name)
	if err != nil || !before.Mode().IsRegular() || !ready() {
		return nil
	}
	data, err := readWithin(root, name)
	if err != nil || !ready() {
		return nil
	}
	after, err := dir.Lstat(name)
	if err != nil || !os.SameFile(before, after) || before.Size() != int64(len(data)) || !before.ModTime().Equal(after.ModTime()) {
		return nil
	}
	return data
}
