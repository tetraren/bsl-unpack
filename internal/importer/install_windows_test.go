package importer

import (
	"bsl-sync-client/projectindex"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallReplayAndDeletion(t *testing.T) {
	ctx := context.Background()
	project := t.TempDir()
	source := t.TempDir()
	name := filepath.Join(t.TempDir(), "sync.db")
	db, err := projectindex.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	write := func(root, name, body string) {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(source, "sub/picture.png", "one")
	write(source, "main.bsl", "source")
	write(project, "custom.txt", "user")
	if _, err = db.Exec("CREATE TRIGGER failbatch BEFORE INSERT ON unpack_files BEGIN SELECT RAISE(ABORT,'interrupt'); END"); err != nil {
		t.Fatal(err)
	}
	apply := func() (Stats, error) { return Apply(ctx, db, name, project, source, "cf:test", true) }
	if _, err = apply(); err == nil {
		t.Fatal("expected interruption")
	}
	if release, e := projectindex.Guard(ctx, db, false); e == nil {
		release()
		t.Fatal("sync could observe unfinished import")
	}
	if _, err = db.Exec("DROP TRIGGER failbatch"); err != nil {
		t.Fatal(err)
	}
	if _, err = apply(); err != nil {
		t.Fatal(err)
	}
	if s, e := apply(); e != nil || s.Cached != 2 {
		t.Fatalf("repeat %+v %v", s, e)
	}
	f := filepath.Join(source, "sub/picture.png")
	if err = os.Remove(f); err != nil {
		t.Fatal(err)
	}
	if s, e := apply(); e != nil || s.Removed != 1 {
		t.Fatalf("delete %+v %v", s, e)
	}
	found, e := filepath.Glob(filepath.Join(project, ".deleted", "*", "sub", "picture.png"))
	if e != nil || len(found) != 1 {
		t.Fatal(found, e)
	}
	for _, p := range []string{found[0], filepath.Join(project, "custom.txt")} {
		if _, err = os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = os.Stat(filepath.Join(project, "sub", "picture.png")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
