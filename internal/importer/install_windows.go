package importer

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unsafe"

	"bsl-sync-client/projectindex"
	"golang.org/x/sys/windows"
)

var ErrConflict = errors.New("конфликт: пересчитайте локальный индекс и проверьте рабочий файл")

type Stats struct {
	Created int `json:"created"`
	Changed int `json:"changed"`
	Removed int `json:"removed"`
	Skipped int `json:"skipped"`
	Cached  int `json:"cached"`
	Kept    int `json:"kept_local"`
}

func token() string { var salt [16]byte; rand.Read(salt[:]); return hex.EncodeToString(salt[:]) }

// Pin each directory against rename or removal while using native path-based Windows operations.
func pin(dir string) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, err
	}
	var st windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(h, &st)
	if err != nil || st.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || st.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		windows.CloseHandle(h)
		return 0, fmt.Errorf("небезопасный каталог %s", dir)
	}
	return h, nil
}

func dirPins(folder, relative string, create bool) (func(), error) {
	var held []windows.Handle
	release := func() {
		for _, h := range held {
			windows.CloseHandle(h)
		}
	}
	dirs := []string{folder}
	if relative != "." {
		for _, part := range strings.Split(relative, "/") {
			dirs = append(dirs, filepath.Join(dirs[len(dirs)-1], part))
		}
	}
	for i, dir := range dirs {
		if create && i > 0 {
			if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
				release()
				return nil, err
			}
		}
		h, err := pin(dir)
		if err != nil {
			release()
			return nil, err
		}
		held = append(held, h)
	}
	return release, nil
}

// One live operation per database and per physical project. Kernel handles close on process exit.
func Lock(key string) (func(), error) {
	digest := sha256.Sum256([]byte(strings.ToLower(key)))
	p, _ := windows.UTF16PtrFromString(fmt.Sprintf("Local\\BSLUnpack-%x", digest))
	h, err := windows.CreateEvent(nil, 1, 0, p)
	if err != nil {
		if h != 0 {
			windows.CloseHandle(h)
		}
		return nil, fmt.Errorf("проект или база заняты: %w", err)
	}
	return func() { windows.CloseHandle(h) }, nil
}

var replaceFile = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReplaceFileW")

func install(ctx context.Context, root, src *os.Root, name string, decision Decision, old, next, operation string, buf []byte) (projectindex.File, error) {
	parent := path.Dir(name)
	release, err := dirPins(root.Name(), parent, decision == Create)
	if err != nil {
		return projectindex.File{}, err
	}
	defer release()
	backup := path.Join(".deleted", operation, name)
	var temp string
	var held *os.File
	if decision != Remove {
		temp = path.Join(parent, ".bslunpack-tmp-"+token())
		var f *os.File
		if decision == Create {
			p := windows.StringToUTF16Ptr(filepath.Join(root.Name(), filepath.FromSlash(temp)))
			var handle windows.Handle
			handle, err = windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE, nil, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
			if err == nil {
				f = os.NewFile(uintptr(handle), temp)
				held = f
				defer held.Close()
			}
		} else {
			f, err = root.OpenFile(temp, os.O_EXCL|os.O_CREATE|os.O_RDWR, 0600)
		}
		if err != nil {
			return projectindex.File{}, err
		}
		defer root.Remove(temp)
		from, err := src.Open(name)
		if err == nil {
			h := sha256.New()
			_, err = io.CopyBuffer(io.MultiWriter(f, h), from, buf)
			from.Close()
			if err == nil && hex.EncodeToString(h.Sum(nil)) != next {
				err = errors.New("источник изменился")
			}
		}
		if err == nil {
			err = f.Sync()
		}
		if held == nil {
			closeErr := f.Close()
			if err == nil {
				err = closeErr
			}
		}
		if err != nil {
			return projectindex.File{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return projectindex.File{}, err
	}
	if decision == Create {
		// With no REPLACE_EXISTING flag, a concurrent creator wins without data loss.
		from := windows.StringToUTF16Ptr(filepath.Join(root.Name(), filepath.FromSlash(temp)))
		to := windows.StringToUTF16Ptr(filepath.Join(root.Name(), filepath.FromSlash(name)))
		if err = windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH); err != nil {
			return projectindex.File{}, err
		}
		return projectindex.Recorded(held, next)
	} else {
		releaseBackup, err := dirPins(root.Name(), path.Dir(backup), true)
		if err != nil {
			return projectindex.File{}, err
		}
		defer releaseBackup()
		if _, err := root.Lstat(backup); !errors.Is(err, fs.ErrNotExist) {
			return projectindex.File{}, fmt.Errorf("занят путь восстановления %s", backup)
		}
		if decision == Replace {
			ptr := func(s string) *uint16 {
				return windows.StringToUTF16Ptr(filepath.Join(root.Name(), filepath.FromSlash(s)))
			}
			a, b, c := ptr(name), ptr(temp), ptr(backup)
			result, _, err := replaceFile.Call(uintptr(unsafe.Pointer(a)), uintptr(unsafe.Pointer(b)), uintptr(unsafe.Pointer(c)), 0, 0, 0)
			if result == 0 {
				return projectindex.File{}, err
			}
		} else {
			from := windows.StringToUTF16Ptr(filepath.Join(root.Name(), filepath.FromSlash(name)))
			to := windows.StringToUTF16Ptr(filepath.Join(root.Name(), filepath.FromSlash(backup)))
			if err := windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH); err != nil {
				return projectindex.File{}, err
			}
		}
		displaced, err := projectindex.Observe(ctx, root, backup, buf)
		if err != nil || displaced.SHA256 != old {
			return projectindex.File{}, fmt.Errorf("%w; перемещённая версия сохранена в %s", ErrConflict, backup)
		}
		if decision == Remove {
			return projectindex.File{}, nil
		}
		if err := root.Remove(backup); err != nil {
			return projectindex.File{}, err
		}
	}
	// A reader can reuse the hash only when the current path still names the installed bytes.
	return projectindex.Observe(ctx, root, name, buf)
}

func Apply(ctx context.Context, db *sql.DB, dbPath, folder, decoded, identity string, useCache bool) (s Stats, err error) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return s, err
	}
	defer root.Close()
	id, err := projectindex.FolderID(root)
	if err != nil {
		return s, err
	}
	unlock, err := Lock(id)
	if err != nil {
		return s, err
	}
	defer unlock()
	input, err := os.OpenRoot(decoded)
	if err != nil {
		return s, err
	}
	defer input.Close()
	incoming := map[string]string{}
	folded := map[string]string{}
	var paths []string
	buf := make([]byte, 256<<10)
	err = fs.WalkDir(input.FS(), ".", func(name string, d fs.DirEntry, e error) error {
		if e != nil || name == "." {
			return e
		}
		key := strings.ToUpper(name)
		if !safeName(name) || folded[key] != "" || strings.HasPrefix(strings.ToLower(d.Name()), ".bslunpack-tmp-") {
			return fmt.Errorf("недопустимый путь %s", name)
		}
		folded[key] = name
		local := filepath.Join(folder, filepath.FromSlash(name))
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			if strings.EqualFold(local, dbPath+suffix) {
				return fmt.Errorf("путь SQLite в контейнере %s", name)
			}
		}
		info, e := d.Info()
		if e != nil {
			return e
		}
		if projectindex.IsLink(info) {
			return fmt.Errorf("ссылка: %s", name)
		}
		if d.IsDir() {
			return nil
		}
		f, e := projectindex.Observe(ctx, input, name, buf)
		if e == nil {
			incoming[name] = f.SHA256
			paths = append(paths, name)
		}
		return e
	})
	if err != nil {
		return s, err
	}
	sort.Strings(paths)
	digest := sha256.New()
	for _, p := range paths {
		fmt.Fprintf(digest, "%s\x00%s\n", p, incoming[p])
	}
	manifest := hex.EncodeToString(digest.Sum(nil))
	var previous, pending string
	err = db.QueryRowContext(ctx, "SELECT identity,pending FROM unpack_project WHERE root_id=?", id).Scan(&previous, &pending)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return s, err
	}
	if previous != "" && previous != identity {
		return s, errors.New("папка принадлежит другой конфигурации или расширению")
	}
	if pending != "" && pending != manifest {
		return s, errors.New("завершите прерванный импорт прежним контейнером")
	}
	var complete int
	err = db.QueryRowContext(ctx, "SELECT complete FROM local_project WHERE root_id=?", id).Scan(&complete)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return s, err
	}
	if !useCache || complete != 1 || pending != "" {
		if _, err = projectindex.ReindexLocked(ctx, db, folder, dbPath); err != nil {
			return s, err
		}
	}
	inspector, err := NewInspector(ctx, db, root, true)
	if err != nil {
		return s, err
	}
	base := map[string]string{}
	rows, err := db.QueryContext(ctx, "SELECT path,sha256 FROM unpack_files WHERE root_id=?", id)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var p, h string
		if err = rows.Scan(&p, &h); err != nil {
			rows.Close()
			return s, err
		}
		if !safeName(p) || folded[strings.ToUpper(p)] != "" && folded[strings.ToUpper(p)] != p {
			rows.Close()
			return s, fmt.Errorf("коллизия пути %s", p)
		}
		base[p] = h
		if incoming[p] == "" {
			paths = append(paths, p)
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return s, err
	}
	rows.Close()
	type action struct {
		p string
		d Decision
	}
	var actions []action
	for _, p := range paths {
		var old *State
		if h, ok := base[p]; ok {
			old = &State{true, h}
		}
		h := incoming[p]
		prior := inspector.known[p]
		compared, e := inspector.Inspect(ctx, p, old, State{h != "", h})
		if e != nil {
			return s, e
		}
		switch compared.Decision {
		case Conflict:
			return s, fmt.Errorf("%w: %s", ErrConflict, p)
		case KeepLocal:
			s.Kept++
		case Unchanged:
			s.Skipped++
			if useCache && compared.FromCache {
				s.Cached++
			}
		}
		if compared.Decision == Create || compared.Decision == Remove || compared.Decision == Replace || base[p] != h || prior != inspector.known[p] {
			actions = append(actions, action{p, compared.Decision})
		}
	}
	if len(actions) == 0 && pending == "" {
		return s, nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return s, err
	}
	if _, err = tx.Exec("INSERT INTO unpack_project VALUES(?,?,?) ON CONFLICT(root_id) DO UPDATE SET pending=excluded.pending", id, identity, manifest); err == nil {
		_, err = tx.Exec("UPDATE local_project SET complete=0,generation=generation+1 WHERE root_id=?", id)
	}
	if err != nil {
		tx.Rollback()
		return s, err
	}
	if err = tx.Commit(); err != nil {
		return s, err
	}
	op := token()
	type observation struct {
		p, hash string
		file    projectindex.File
	}
	batch := make([]observation, 0, 256)
	flush := func() error {
		tx, e := db.BeginTx(ctx, nil)
		if e != nil {
			return e
		}
		defer tx.Rollback()
		for _, row := range batch {
			if base[row.p] != row.hash {
				if row.hash == "" {
					_, e = tx.Exec("DELETE FROM unpack_files WHERE root_id=? AND path=?", id, row.p)
				} else {
					_, e = tx.Exec("INSERT INTO unpack_files VALUES(?,?,?) ON CONFLICT(root_id,path) DO UPDATE SET sha256=excluded.sha256", id, row.p, row.hash)
				}
				if e != nil {
					return e
				}
			}
			f := row.file
			if f.SHA256 == "" {
				_, e = tx.Exec("DELETE FROM fs_observations WHERE root_id=? AND path=?", id, row.p)
			} else {
				_, e = tx.Exec("INSERT OR REPLACE INTO fs_observations(root_id,path,size,mtime_ns,sha256,stamp) VALUES(?,?,?,?,?,?)", id, row.p, f.Size, f.MtimeNS, f.SHA256, f.Stamp)
			}
			if e != nil {
				return e
			}
		}
		batch = batch[:0]
		return tx.Commit()
	}
	for i, a := range actions {
		p := a.p
		h := incoming[p]
		var file projectindex.File
		switch a.d {
		case Create, Replace, Remove:
			file, err = install(ctx, root, input, p, a.d, base[p], h, op, buf)
			if err != nil {
				return s, fmt.Errorf("%s: %w", p, err)
			}
			if a.d != Remove && file.SHA256 != h {
				return s, fmt.Errorf("%w: %s", ErrConflict, p)
			}
			switch a.d {
			case Create:
				s.Created++
			case Replace:
				s.Changed++
			case Remove:
				s.Removed++
			}
		case KeepLocal:
			file = inspector.known[p]
		case Unchanged:
			if h != "" {
				file = inspector.known[p]
				if file.SHA256 != h {
					file, err = projectindex.Observe(ctx, root, p, buf)
					if err != nil || file.SHA256 != h {
						return s, fmt.Errorf("%w: %s", ErrConflict, p)
					}
				}
			}
		}
		batch = append(batch, observation{p, h, file})
		if len(batch) == cap(batch) || i == len(actions)-1 {
			if err = flush(); err != nil {
				return s, err
			}
		}
	}
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		return s, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE unpack_project SET pending='' WHERE root_id=?", id); err != nil {
		return s, err
	}
	if _, err = tx.Exec("UPDATE local_project SET complete=1 WHERE root_id=?", id); err != nil {
		return s, err
	}
	return s, tx.Commit()
}
