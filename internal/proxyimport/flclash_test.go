package proxyimport

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ncruces/go-sqlite3"
)

func writeFlClashDB(t *testing.T, root, sql string) []byte {
	t.Helper()
	path := filepath.Join(root, "database.sqlite")
	db, err := sqlite3.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(sql); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestFlClashProfileMetadata(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"1732000000001.yaml", "2.yaml", "3.yaml", "4.yaml", "5.yaml", "6.yaml", "7.yaml", "08.yaml", "9.json"} {
		writeConfig(t, root, "profiles/"+name, testNode)
	}
	writeConfig(t, root, "8.yaml", testNode)
	writeConfig(t, root, "shared_preferences.json", `{"flutter.config":"{\"currentProfileId\":1732000000001}"}`)
	before := writeFlClashDB(t, root, `
    CREATE TABLE profiles(id INTEGER PRIMARY KEY, type TEXT NOT NULL, label TEXT NOT NULL, url TEXT NOT NULL);
    INSERT INTO profiles VALUES
      (1732000000001,'url','  上海专线  ','https://login:private-pass@provider.invalid/list?token=private-token'),
      (2,'file','离线配置','https://private.invalid'),
      (3,'url','非 HTTPS','http://private.invalid'),
      (4,'url','https://provider.invalid/?token=private-token','https://provider.invalid/?token=private-token'),
      (5,'custom','本地自选','https://private.invalid'),
      (6,'url','',''),
      (8,'url','private-unmatched','https://private.invalid'),
      (9,'url','private-json','https://private.invalid'),
      (10,'url','private-missing','https://private.invalid');`)
	got := Scan([]Location{{"FlClash", root, FlClash, ""}}, []byte("session"))
	view := mustJSON(t, got)
	if strings.Contains(view, "private") || strings.Contains(view, "provider.invalid") || strings.Contains(view, root) {
		t.Fatal("credentials, unmatched database records or paths in config list")
	}
	byName := map[string]Config{}
	for _, c := range got {
		if c.Error != "" || c.Refreshable || c.Nodes != 1 {
			t.Fatal(view)
		}
		byName[c.Name] = c
	}
	if len(got) != 10 || !byName["上海专线"].Current {
		t.Fatalf("missing profile label or selection: %s", view)
	}
	for _, name := range []string{"离线配置", "非 HTTPS", "本地自选", "6.yaml", "7.yaml", "8.yaml", "08.yaml", "9.json"} {
		if c, ok := byName[name]; !ok || c.URL != "" {
			t.Fatalf("wrong match for %s", name)
		}
	}
	after, err := os.ReadFile(filepath.Join(root, "database.sqlite"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("modified client database")
	}
}

func TestFlClashUnavailableMetadataStillImports(t *testing.T) {
	for _, kind := range []string{"invalid", "schema", "view", "duplicate", "outside", "wal", "journal", "large"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			writeConfig(t, root, "profiles/1.yaml", testNode)
			const sql = `CREATE TABLE profiles(id INTEGER,type TEXT,label TEXT,url TEXT);
            INSERT INTO profiles VALUES(1,'url','private','https://private.invalid');`
			switch kind {
			case "invalid":
				writeConfig(t, root, "database.sqlite", "damaged")
			case "schema":
				writeFlClashDB(t, root, "CREATE TABLE profiles(id INTEGER)")
			case "view":
				writeFlClashDB(t, root, "CREATE VIEW profiles AS SELECT 1 AS id,'url' AS type,'private' AS label,'https://private.invalid' AS url")
			case "duplicate":
				writeFlClashDB(t, root, sql+"INSERT INTO profiles SELECT * FROM profiles;")
			case "outside":
				outside := t.TempDir()
				writeFlClashDB(t, outside, sql)
				if err := os.Symlink(filepath.Join(outside, "database.sqlite"), filepath.Join(root, "database.sqlite")); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			case "wal", "journal":
				writeFlClashDB(t, root, sql)
				writeConfig(t, root, "database.sqlite-"+kind, "not checkpointed")
			case "large":
				writeFlClashDB(t, root, sql)
				if err := os.Truncate(filepath.Join(root, "database.sqlite"), 9<<20); err != nil {
					t.Fatal(err)
				}
			}
			got := Scan([]Location{{"FlClash", root, FlClash, ""}}, []byte("session"))
			if len(got) != 1 || got[0].Name != "1.yaml" || got[0].Nodes != 1 || got[0].Error != "" || got[0].URL != "" {
				t.Fatal("metadata changed or blocked file import")
			}
		})
	}
}
