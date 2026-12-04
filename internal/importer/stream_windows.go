package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"bsl-sync-client/projectindex"
	"bslunpack/internal/codec"
	"golang.org/x/sys/windows"
)

// StreamOptions configures a zero-temp-file streaming unpack into a project folder.
type StreamOptions struct {
	DB           *sql.DB
	DBPath       string
	Folder       string
	EnginePath   string
	Container    string
	Ext          string // ".cf" or ".cfe"
	UseCache     bool
	CreateOnly   bool
	IgnoreErrors bool
	Progress     func(stage string)
}

type dbUpdate struct {
	rel       string
	baseDiff  bool
	newHash   string // empty => delete from unpack_files
	file      projectindex.File
	deleteObs bool
}

// ApplyStream decodes a CF/CFE container via ibcmd-rs --stream-stdout into
// memory, hashes files in parallel, skips unchanged files by comparing against
// SQLite (unpack_files / fs_observations), and writes only new/changed files
// directly to the destination folder without creating temporary files.
func ApplyStream(ctx context.Context, opts StreamOptions) (s Stats, err error) {
	notify := func(stage string) {
		if opts.Progress != nil {
			opts.Progress(stage)
		}
	}

	notify("xml_prepare")
	viewPath, versions, cleanupView, err := codec.AdaptContainer(ctx, opts.Container)
	if err != nil {
		return s, err
	}
	defer cleanupView()

	if opts.CreateOnly {
		if err := os.Mkdir(opts.Folder, 0700); err != nil {
			return s, err
		}
	} else {
		if err := os.MkdirAll(opts.Folder, 0700); err != nil {
			return s, err
		}
	}
	info, err := os.Lstat(opts.Folder)
	if err != nil {
		return s, err
	}
	if projectindex.IsLink(info) {
		return s, errors.New("папка проекта является ссылкой")
	}

	root, err := os.OpenRoot(opts.Folder)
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

	var previousIdentity, pending string
	var previousPartial int
	err = opts.DB.QueryRowContext(ctx, "SELECT identity,pending,partial_errors FROM unpack_project WHERE root_id=?", id).Scan(&previousIdentity, &pending, &previousPartial)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return s, err
	}

	var complete int
	err = opts.DB.QueryRowContext(ctx, "SELECT complete FROM local_project WHERE root_id=?", id).Scan(&complete)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return s, err
	}
	if !opts.UseCache || complete != 1 || pending != "" {
		notify("index")
		if _, err = projectindex.ReindexLocked(ctx, opts.DB, opts.Folder, opts.DBPath); err != nil {
			return s, err
		}
	}

	// Load current local observations and previous unpack manifest into memory.
	known, err := projectindex.Snapshot(ctx, opts.DB, id, func(string) bool { return true })
	if err != nil {
		return s, err
	}
	base := make(map[string]string, len(known))
	rows, err := opts.DB.QueryContext(ctx, "SELECT path,sha256 FROM unpack_files WHERE root_id=?", id)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var p, h string
		if err = rows.Scan(&p, &h); err != nil {
			rows.Close()
			return s, err
		}
		if !safeName(p) {
			rows.Close()
			return s, fmt.Errorf("коллизия пути %s", p)
		}
		base[p] = h
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return s, err
	}
	rows.Close()

	// Pre-check identity when updating an existing project so we never touch files
	// belonging to a different configuration or extension.
	if previousIdentity != "" {
		cfgIdentity, err := probeConfigurationIdentity(ctx, opts.EnginePath, viewPath, opts.Ext)
		if err != nil {
			return s, err
		}
		if cfgIdentity != previousIdentity {
			return s, errors.New("папка принадлежит другой конфигурации или расширению")
		}
	}

	op := token()
	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()

	var (
		mu             sync.Mutex
		folded         = make(map[string]string, len(base)+1024)
		seen           = make(map[string]struct{}, len(base)+1024)
		metaObjects    = make(map[string]*codec.MetaObjectInfo)
		updates        = make([]dbUpdate, 0, 1024)
		createdDirs    = make(map[string]struct{}, 1024)
		resolvedID     string
		markedPending  bool
		firstErr       error
		errOnce        sync.Once
		statCreated    atomic.Int64
		statChanged    atomic.Int64
		statSkipped    atomic.Int64
		statCached     atomic.Int64
		statKept       atomic.Int64
	)

	setErr := func(e error) {
		errOnce.Do(func() {
			mu.Lock()
			firstErr = e
			mu.Unlock()
			cancelStream()
		})
	}
	getErr := func() error {
		mu.Lock()
		defer mu.Unlock()
		return firstErr
	}

	markPendingOnce := func(ident string) error {
		mu.Lock()
		if markedPending {
			mu.Unlock()
			return nil
		}
		markedPending = true
		mu.Unlock()
		if ident == "" {
			ident = previousIdentity
		}
		tx, e := opts.DB.BeginTx(ctx, nil)
		if e != nil {
			return e
		}
		if _, e = tx.Exec("INSERT INTO unpack_project(root_id,identity,pending) VALUES(?,?,?) ON CONFLICT(root_id) DO UPDATE SET pending=excluded.pending", id, ident, "stream:"+op); e == nil {
			_, e = tx.Exec("UPDATE local_project SET complete=0,generation=generation+1 WHERE root_id=?", id)
		}
		if e != nil {
			tx.Rollback()
			return e
		}
		return tx.Commit()
	}

	ensureDir := func(relParent string) error {
		if relParent == "." || relParent == "" {
			return nil
		}
		mu.Lock()
		_, ok := createdDirs[relParent]
		mu.Unlock()
		if ok {
			return nil
		}
		absDir := filepath.Join(opts.Folder, filepath.FromSlash(relParent))
		if err := os.MkdirAll(absDir, 0700); err != nil {
			return err
		}
		mu.Lock()
		createdDirs[relParent] = struct{}{}
		mu.Unlock()
		return nil
	}

	dbExcludes := [4]string{opts.DBPath, opts.DBPath + "-wal", opts.DBPath + "-shm", opts.DBPath + "-journal"}

	processFile := func(rel string, data []byte) error {
		if !safeName(rel) || strings.HasPrefix(strings.ToLower(path.Base(rel)), ".bslunpack-tmp-") {
			return fmt.Errorf("недопустимый путь %s", rel)
		}
		absLocal := filepath.Join(opts.Folder, filepath.FromSlash(rel))
		for _, ex := range dbExcludes {
			if strings.EqualFold(absLocal, ex) {
				return fmt.Errorf("путь SQLite в контейнере %s", rel)
			}
		}

		upper := strings.ToUpper(rel)
		mu.Lock()
		if prev, dup := folded[upper]; dup && prev != rel {
			mu.Unlock()
			return fmt.Errorf("коллизия пути %s", rel)
		}
		folded[upper] = rel
		seen[rel] = struct{}{}
		mu.Unlock()

		fixed, err := codec.FixDocumentFormXML(rel, data)
		if err != nil {
			return err
		}

		if len(versions) > 0 {
			if mInfo, ok := codec.ParseMetaDataObject(rel, fixed); ok {
				mu.Lock()
				metaObjects[rel] = mInfo
				mu.Unlock()
			}
		}

		if rel == "Configuration.xml" {
			cfgID, err := parseConfigIdentityBytes(fixed, opts.Ext)
			if err != nil {
				return err
			}
			if previousIdentity != "" && previousIdentity != cfgID {
				return errors.New("папка принадлежит другой конфигурации или расширению")
			}
			mu.Lock()
			resolvedID = cfgID
			mu.Unlock()
		}

		sum := sha256.Sum256(fixed)
		h := hex.EncodeToString(sum[:])

		baseHash, inBase := base[rel]
		knownFile, inKnown := known[rel]

		// Fast path: hash matches SQLite observation -> skip disk completely.
		if inKnown && knownFile.SHA256 == h {
			statSkipped.Add(1)
			if opts.UseCache {
				statCached.Add(1)
			}
			if !inBase || baseHash != h {
				mu.Lock()
				updates = append(updates, dbUpdate{
					rel:      rel,
					baseDiff: true,
					newHash:  h,
					file:     knownFile,
				})
				mu.Unlock()
			}
			return nil
		}

		// Three-way comparison against local state.
		var baseState *State
		if inBase {
			baseState = &State{Present: true, SHA256: baseHash}
		}
		var localState State
		if inKnown {
			localState = State{Present: true, SHA256: knownFile.SHA256}
		}
		incomingState := State{Present: true, SHA256: h}

		var decision Decision
		switch {
		case localState == incomingState:
			decision = Unchanged
		case baseState != nil && incomingState == *baseState:
			decision = KeepLocal
		case (baseState != nil && localState != *baseState) || (baseState == nil && localState.Present):
			decision = Conflict
		case !localState.Present:
			decision = Create
		default:
			decision = Replace
		}

		switch decision {
		case Conflict:
			return fmt.Errorf("%w: %s", ErrConflict, rel)
		case KeepLocal:
			statKept.Add(1)
			return nil
		case Unchanged:
			statSkipped.Add(1)
			return nil
		case Create:
			if err := markPendingOnce(resolvedID); err != nil {
				return err
			}
			if err := ensureDir(path.Dir(rel)); err != nil {
				return err
			}
			rec, err := writeDirectCreate(opts.Folder, rel, fixed, h)
			if err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
			statCreated.Add(1)
			mu.Lock()
			updates = append(updates, dbUpdate{
				rel:      rel,
				baseDiff: !inBase || baseHash != h,
				newHash:  h,
				file:     rec,
			})
			mu.Unlock()
			return nil
		case Replace:
			if err := markPendingOnce(resolvedID); err != nil {
				return err
			}
			// Guard against concurrent offline edit when --use-cache is active:
			// verify current file still matches baseHash if stat changed.
			if opts.UseCache {
				if err := verifyUnmodifiedLocal(opts.Folder, rel, knownFile, baseHash); err != nil {
					return err
				}
			}
			if err := ensureDir(path.Dir(rel)); err != nil {
				return err
			}
			rec, err := writeDirectReplace(opts.Folder, rel, fixed, h)
			if err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
			statChanged.Add(1)
			mu.Lock()
			updates = append(updates, dbUpdate{
				rel:      rel,
				baseDiff: baseHash != h,
				newHash:  h,
				file:     rec,
			})
			mu.Unlock()
			return nil
		}
		return nil
	}

	notify("xml_write")

	type streamJob struct {
		rel  string
		data []byte
	}
	workers := runtime.GOMAXPROCS(0)
	if workers < 2 {
		workers = 2
	}
	jobs := make(chan streamJob, workers*4)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				if getErr() != nil {
					continue
				}
				if err := processFile(job.rel, job.data); err != nil {
					setErr(err)
				}
			}
		}()
	}

	report, streamErr := codec.StreamExportWithOptions(streamCtx, opts.EnginePath, viewPath, codec.StreamExportOptions{
		IgnoreErrors: opts.IgnoreErrors,
	}, func(rel string, data []byte) error {
		if getErr() != nil {
			return getErr()
		}
		// For CFE extensions, ConfigDumpInfo.xml is reconstructed canonically at the end.
		if len(versions) > 0 && rel == "ConfigDumpInfo.xml" {
			return nil
		}
		jobs <- streamJob{rel: rel, data: data}
		return nil
	})
	close(jobs)
	wg.Wait()

	if err := getErr(); err != nil {
		return s, err
	}
	if streamErr != nil {
		return s, streamErr
	}

	notify("xml_finalize")
	if resolvedID == "" {
		return s, errors.New("в выгрузке отсутствует Configuration.xml")
	}

	// Reconstruct and apply CFE ConfigDumpInfo.xml in memory.
	if len(versions) > 0 {
		invBytes, err := codec.BuildExtensionConfigDumpInfo(report.Export.Storage.Entries, versions, metaObjects)
		if err != nil {
			return s, err
		}
		if err := processFile("ConfigDumpInfo.xml", invBytes); err != nil {
			return s, err
		}
	}

	// Handle files removed in the new container: move to .deleted/<op>/<rel>.
	var statRemoved int
	for p, baseHash := range base {
		if _, stillPresent := seen[p]; stillPresent {
			continue
		}
		if err := ctx.Err(); err != nil {
			return s, err
		}
		knownFile, inKnown := known[p]
		if !inKnown {
			// Already absent on disk; remove from unpack_files.
			updates = append(updates, dbUpdate{
				rel:       p,
				baseDiff:  true,
				newHash:   "",
				deleteObs: true,
			})
			continue
		}
		if knownFile.SHA256 != baseHash {
			return s, fmt.Errorf("%w: %s", ErrConflict, p)
		}
		if err := markPendingOnce(resolvedID); err != nil {
			return s, err
		}
		backupRel := path.Join(".deleted", op, p)
		backupAbs := filepath.Join(opts.Folder, filepath.FromSlash(backupRel))
		if err := os.MkdirAll(filepath.Dir(backupAbs), 0700); err != nil {
			return s, err
		}
		if _, err := os.Lstat(backupAbs); !errors.Is(err, fs.ErrNotExist) {
			return s, fmt.Errorf("занят путь восстановления %s", backupRel)
		}
		srcAbs := filepath.Join(opts.Folder, filepath.FromSlash(p))
		if err := windows.MoveFileEx(windows.StringToUTF16Ptr(srcAbs), windows.StringToUTF16Ptr(backupAbs), windows.MOVEFILE_WRITE_THROUGH); err != nil {
			return s, fmt.Errorf("%s: %w", p, err)
		}
		// Verify moved file hash matched baseHash (protects against concurrent edit).
		movedBytes, err := os.ReadFile(backupAbs)
		if err != nil {
			return s, err
		}
		movedSum := sha256.Sum256(movedBytes)
		if hex.EncodeToString(movedSum[:]) != baseHash {
			return s, fmt.Errorf("%w; перемещённая версия сохранена в %s", ErrConflict, backupRel)
		}
		statRemoved++
		updates = append(updates, dbUpdate{
			rel:       p,
			baseDiff:  true,
			newHash:   "",
			deleteObs: true,
		})
	}

	var errorDetails []string
	var summaryLines []string
	for i, se := range report.SkippedErrors {
		line := strings.TrimSpace(se.Message)
		if line == "" {
			line = se.LogicalName
		} else if se.LogicalName != "" && !strings.Contains(line, `\`) && !strings.Contains(line, `/`) && !strings.Contains(line, se.LogicalName) {
			line = fmt.Sprintf("%s: %s", se.LogicalName, line)
		}
		if i < 50 {
			errorDetails = append(errorDetails, line)
		}
		if i < 10 {
			summaryLines = append(summaryLines, line)
		}
	}
	skippedErrCount := len(report.SkippedErrors)
	partialSummary := strings.Join(summaryLines, "\n")

	s = Stats{
		Created:       int(statCreated.Load()),
		Changed:       int(statChanged.Load()),
		Removed:       statRemoved,
		Skipped:       int(statSkipped.Load()),
		Cached:        int(statCached.Load()),
		Kept:          int(statKept.Load()),
		SkippedErrors: skippedErrCount,
		ErrorDetails:  errorDetails,
	}

	if len(updates) == 0 && pending == "" && previousIdentity == resolvedID && previousPartial == skippedErrCount {
		return s, nil
	}

	// Single atomic SQLite transaction for all manifest & observation updates.
	tx, err := opts.DB.BeginTx(ctx, nil)
	if err != nil {
		return s, err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`INSERT INTO unpack_project(root_id,identity,pending,partial_errors,partial_summary) VALUES(?,?,?,?,?)
		 ON CONFLICT(root_id) DO UPDATE SET identity=excluded.identity, pending='', partial_errors=excluded.partial_errors, partial_summary=excluded.partial_summary`,
		id, resolvedID, "", skippedErrCount, partialSummary,
	); err != nil {
		return s, err
	}
	stmtDelUnpack, err := tx.Prepare("DELETE FROM unpack_files WHERE root_id=? AND path=?")
	if err != nil {
		return s, err
	}
	defer stmtDelUnpack.Close()
	stmtUpsertUnpack, err := tx.Prepare("INSERT INTO unpack_files VALUES(?,?,?) ON CONFLICT(root_id,path) DO UPDATE SET sha256=excluded.sha256")
	if err != nil {
		return s, err
	}
	defer stmtUpsertUnpack.Close()
	stmtDelObs, err := tx.Prepare("DELETE FROM fs_observations WHERE root_id=? AND path=?")
	if err != nil {
		return s, err
	}
	defer stmtDelObs.Close()
	stmtUpsertObs, err := tx.Prepare("INSERT OR REPLACE INTO fs_observations(root_id,path,size,mtime_ns,sha256,stamp) VALUES(?,?,?,?,?,?)")
	if err != nil {
		return s, err
	}
	defer stmtUpsertObs.Close()

	for _, u := range updates {
		if u.baseDiff {
			if u.newHash == "" {
				if _, err := stmtDelUnpack.Exec(id, u.rel); err != nil {
					return s, err
				}
			} else {
				if _, err := stmtUpsertUnpack.Exec(id, u.rel, u.newHash); err != nil {
					return s, err
				}
			}
		}
		if u.deleteObs || u.file.SHA256 == "" {
			if _, err := stmtDelObs.Exec(id, u.rel); err != nil {
				return s, err
			}
		} else {
			if _, err := stmtUpsertObs.Exec(id, u.rel, u.file.Size, u.file.MtimeNS, u.file.SHA256, u.file.Stamp); err != nil {
				return s, err
			}
		}
	}

	if _, err := tx.Exec("INSERT INTO local_project(root_id,generation,complete) VALUES(?,1,1) ON CONFLICT(root_id) DO UPDATE SET complete=1", id); err != nil {
		return s, err
	}
	return s, tx.Commit()
}

func writeDirectCreate(folder, rel string, data []byte, shaHex string) (projectindex.File, error) {
	abs := filepath.Join(folder, filepath.FromSlash(rel))
	f, err := os.OpenFile(abs, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return projectindex.File{}, fmt.Errorf("%w: %s", ErrConflict, rel)
		}
		return projectindex.File{}, err
	}
	_, writeErr := f.Write(data)
	var rec projectindex.File
	var recErr error
	if writeErr == nil {
		rec, recErr = projectindex.Recorded(f, shaHex)
	}
	closeErr := f.Close()
	if writeErr != nil {
		os.Remove(abs)
		return projectindex.File{}, writeErr
	}
	if closeErr != nil {
		return projectindex.File{}, closeErr
	}
	if recErr != nil {
		return projectindex.File{}, recErr
	}
	return rec, nil
}

func writeDirectReplace(folder, rel string, data []byte, shaHex string) (projectindex.File, error) {
	abs := filepath.Join(folder, filepath.FromSlash(rel))
	f, err := os.OpenFile(abs, os.O_WRONLY|os.O_TRUNC|os.O_CREATE, 0600)
	if err != nil {
		return projectindex.File{}, err
	}
	_, writeErr := f.Write(data)
	var rec projectindex.File
	var recErr error
	if writeErr == nil {
		rec, recErr = projectindex.Recorded(f, shaHex)
	}
	closeErr := f.Close()
	if writeErr != nil {
		return projectindex.File{}, writeErr
	}
	if closeErr != nil {
		return projectindex.File{}, closeErr
	}
	if recErr != nil {
		return projectindex.File{}, recErr
	}
	return rec, nil
}

func verifyUnmodifiedLocal(folder, rel string, known projectindex.File, baseHash string) error {
	abs := filepath.Join(folder, filepath.FromSlash(rel))
	st, err := os.Lstat(abs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if projectindex.IsLink(st) {
		return fmt.Errorf("ссылка в проекте: %s", rel)
	}
	if st.Size() == known.Size && st.ModTime().UnixNano() == known.MtimeNS {
		return nil
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != baseHash {
		return fmt.Errorf("%w: %s", ErrConflict, rel)
	}
	return nil
}

func probeConfigurationIdentity(ctx context.Context, enginePath, containerPath, ext string) (string, error) {
	var cfgBytes []byte
	_, err := codec.StreamExport(ctx, enginePath, containerPath, []string{"Configuration.xml"}, func(rel string, data []byte) error {
		if rel == "Configuration.xml" {
			cfgBytes = data
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(cfgBytes) == 0 {
		return "", errors.New("отсутствует Configuration.xml в контейнере")
	}
	return parseConfigIdentityBytes(cfgBytes, ext)
}

func parseConfigIdentityBytes(data []byte, expectedExt string) (string, error) {
	var md struct {
		Config struct {
			UUID    string  `xml:"uuid,attr"`
			Purpose *string `xml:"Properties>ConfigurationExtensionPurpose"`
		} `xml:"Configuration"`
	}
	if err := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))).Decode(&md); err != nil {
		return "", err
	}
	if md.Config.UUID == "" {
		return "", errors.New("отсутствует идентификатор конфигурации в Configuration.xml")
	}
	kind := ".cf"
	if md.Config.Purpose != nil {
		kind = ".cfe"
	}
	if expectedExt != "" && kind != expectedExt {
		return "", errors.New("тип выгруженного проекта не соответствует контейнеру")
	}
	return kind + ":" + md.Config.UUID, nil
}
