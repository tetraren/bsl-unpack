package importer

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"bsl-sync-client/projectindex"
)

// Inspector consumes normalized paths and hashes from the XML decoder. One instance
// belongs to one import, so clean mode can reuse its read buffer across all files.
type Inspector struct {
	root   *os.Root
	known  map[string]projectindex.File
	buffer []byte
}

func NewInspector(ctx context.Context, db *sql.DB, root *os.Root, useCache bool) (*Inspector, error) {
	i := &Inspector{root: root, buffer: make([]byte, 256*1024)}
	if useCache {
		id, err := projectindex.FolderID(root)
		if err != nil {
			return nil, err
		}
		i.known, err = projectindex.Snapshot(ctx, db, id, func(string) bool { return true })
		if err != nil {
			return nil, err
		}
	}
	return i, nil
}

func safeName(name string) bool {
	if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, `\:<>|"?*`) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if !filepath.IsLocal(part) || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
	}
	top, _, _ := strings.Cut(name, "/")
	return !strings.EqualFold(top, ".deleted") && !strings.EqualFold(top, ".git") && !strings.EqualFold(top, "bsl-sync-data")
}

func (i *Inspector) Inspect(ctx context.Context, name string, base *State, incoming State) (Comparison, error) {
	if err := ctx.Err(); err != nil {
		return Comparison{}, err
	}
	if !safeName(name) {
		return Comparison{}, errors.New("недопустимый путь проекта: " + name)
	}
	var trusted *State
	if f, ok := i.known[name]; ok {
		trusted = &State{Present: true, SHA256: f.SHA256}
	}
	return Compare(i.known != nil, base, incoming, trusted, func() (State, error) {
		f, err := projectindex.Observe(ctx, i.root, name, i.buffer)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				delete(i.known, name)
			}
			return State{}, err
		}
		if i.known != nil {
			i.known[name] = f
		}
		return State{Present: true, SHA256: f.SHA256}, nil
	})
}
