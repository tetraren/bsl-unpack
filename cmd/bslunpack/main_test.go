package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestReindexCLI(t *testing.T) {
	base := t.TempDir()
	tree := filepath.Join(base, "источники #1")
	if err := os.Mkdir(tree, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "image.png"), []byte("png"), 0600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(base, "новая база", "sync.db")
	for i, want := range []int{1, 0} {
		var out, log bytes.Buffer
		if code := run(context.Background(), []string{"reindex", tree, "--json-progress", "--db", db}, nil, &out, &log); code != 0 {
			t.Fatalf("exit=%d %s", code, log.String())
		}
		decoder := json.NewDecoder(&out)
		var start, result struct {
			Event          string
			Files, Updated int
		}
		if err := decoder.Decode(&start); err != nil {
			t.Fatal(err)
		}
		if err := decoder.Decode(&result); err != nil {
			t.Fatal(err)
		}
		if start.Event != "start" || result.Event != "result" || result.Files != 1 || result.Updated != want {
			t.Fatalf("run %d: %+v", i, result)
		}
	}
}
