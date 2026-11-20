package importer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"bsl-sync-client/projectindex"
)

func TestCleanAndCachedObservation(t *testing.T) {
	ctx := context.Background()
	folder := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "nested", "sync.db")
	db, err := projectindex.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root, err := os.OpenRoot(folder)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	bytes := []byte("picture bytes")
	if err := root.WriteFile("Picture.png", bytes, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = projectindex.Reindex(ctx, db, folder, dbPath); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(bytes)
	version := State{Present: true, SHA256: hex.EncodeToString(hash[:])}
	cached, err := NewInspector(ctx, db, root, true)
	if err != nil {
		t.Fatal(err)
	}
	clean, err := NewInspector(ctx, nil, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Remove("Picture.png"); err != nil {
		t.Fatal(err)
	}
	res, err := cached.Inspect(ctx, "Picture.png", &version, version)
	if err != nil || !res.FromCache || res.Decision != Unchanged {
		t.Fatal(res, err)
	}
	res, err = clean.Inspect(ctx, "Picture.png", &version, version)
	if err != nil || res.FromCache || res.Local.Present {
		t.Fatal(res, err)
	}
	for _, name := range []string{"../Picture.png", ".deleted/keep.bsl", "C:/Picture.png"} {
		if _, err := cached.Inspect(ctx, name, nil, version); err == nil {
			t.Fatalf("unsafe path %q", name)
		}
	}
}
