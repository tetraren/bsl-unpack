package importer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

// walkDecoded applies the same Windows path and entry checks to both full exports.
func walkDecoded(ctx context.Context, root *os.Root, folded map[string]string, visit func(string, bool) error) error {
	return fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		key := strings.ToUpper(name)
		if !safeName(name) || folded[key] != "" || strings.HasPrefix(strings.ToLower(d.Name()), ".bslunpack-tmp-") {
			return fmt.Errorf("недопустимый путь %s", name)
		}
		folded[key] = name
		info, err := d.Info()
		if err != nil {
			return err
		}
		if projectindex.IsLink(info) || (!info.IsDir() && !info.Mode().IsRegular()) {
			return fmt.Errorf("ожидался обычный файл или каталог: %s", name)
		}
		return visit(name, info.IsDir())
	})
}

// ValidateExport checks the private output tree without rereading its file contents.
func ValidateExport(ctx context.Context, folder string) (int, error) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	count := 0
	hasInventory := false
	err = walkDecoded(ctx, root, make(map[string]string), func(name string, dir bool) error {
		if !dir {
			count++
			if name == "ConfigDumpInfo.xml" {
				hasInventory = true
			}
		}
		return nil
	})
	if err == nil && !hasInventory {
		return count, errors.New("в полной выгрузке отсутствует ConfigDumpInfo.xml")
	}
	return count, err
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
