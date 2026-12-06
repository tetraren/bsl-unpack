package main

import (
	"bsl-sync-client/projectindex"
	"bslunpack/internal/codec"
	"bslunpack/internal/importer"
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ConfigurationExtensionPurpose is the same discriminator used by the XML compiler.
func readConfiguration(folder string) (id, extension string, err error) {
	f, err := os.Open(filepath.Join(folder, "Configuration.xml"))
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	var md struct {
		Config struct {
			UUID    string  `xml:"uuid,attr"`
			Purpose *string `xml:"Properties>ConfigurationExtensionPurpose"`
		} `xml:"Configuration"`
	}
	if err = xml.NewDecoder(f).Decode(&md); err != nil {
		return "", "", err
	}
	if md.Config.UUID == "" {
		return "", "", errors.New("отсутствует идентификатор конфигурации в Configuration.xml")
	}
	if md.Config.Purpose != nil {
		return md.Config.UUID, ".cfe", nil
	}
	return md.Config.UUID, ".cf", nil
}

func dropTarget(source string) (op, dst string, err error) {
	info, err := os.Lstat(source)
	if err != nil {
		return "", "", err
	}
	if projectindex.IsLink(info) {
		return "", "", errors.New("исходный путь является ссылкой")
	}
	if info.IsDir() {
		if filepath.Dir(source) == source {
			return "", "", errors.New("выберите каталог проекта внутри диска")
		}
		_, ext, err := readConfiguration(source)
		return "pack", source + ext, err
	}
	ext := filepath.Ext(source)
	if !info.Mode().IsRegular() || (!strings.EqualFold(ext, ".cf") && !strings.EqualFold(ext, ".cfe")) {
		return "", "", errors.New("ожидается файл CF/CFE или папка проекта")
	}
	stem := strings.TrimSuffix(filepath.Base(source), ext)
	if !filepath.IsLocal(stem) || strings.HasSuffix(stem, ".") || strings.HasSuffix(stem, " ") {
		return "", "", errors.New("из имени файла нельзя получить имя папки проекта")
	}
	return "unpack", filepath.Join(filepath.Dir(source), stem), nil
}

func confirm(in io.Reader, diag io.Writer, question string) (bool, error) {
	reader := bufio.NewScanner(in)
	for {
		fmt.Fprintln(diag, question)
		if !reader.Scan() {
			return false, reader.Err()
		}
		switch strings.ToLower(strings.TrimSpace(reader.Text())) {
		case "y":
			return true, nil
		case "n":
			return false, nil
		}
	}
}

func convert(ctx context.Context, args []string, in io.Reader, out, diag io.Writer) int {
	exe, e := os.Executable()
	if e != nil {
		fmt.Fprintln(diag, e)
		return 1
	}
	home := filepath.Dir(exe)
	dbPath := filepath.Join(home, "bsl-sync-data", "sync.db")
	op := args[0]
	auto := op != "pack" && op != "unpack"
	if !auto {
		args = args[1:]
	}
	var names []string
	var platform string
	var cache, force, structured, ignoreErrors bool
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--db" && i+1 < len(args):
			i++
			dbPath = args[i]
			if dbPath == "" || strings.HasPrefix(dbPath, "--") {
				fmt.Fprintln(diag, usage)
				return 2
			}
		case strings.HasPrefix(args[i], "--db="):
			dbPath = args[i][5:]
		case args[i] == "--platform" && i+1 < len(args) && (auto || op == "pack"):
			i++
			platform = args[i]
			if platform == "" || strings.HasPrefix(platform, "--") {
				fmt.Fprintln(diag, usage)
				return 2
			}
		case strings.HasPrefix(args[i], "--platform=") && (auto || op == "pack"):
			platform = strings.TrimPrefix(args[i], "--platform=")
		case args[i] == "--use-cache" && (auto || op == "unpack"):
			cache = true
		case args[i] == "--ignore-errors" && (auto || op == "unpack"):
			ignoreErrors = true
		case args[i] == "--force" && (auto || op == "pack"):
			force = true
		case args[i] == "--json-progress":
			structured = true
		case strings.HasPrefix(args[i], "-"):
			fmt.Fprintln(diag, usage)
			return 2
		default:
			names = append(names, args[i])
		}
	}
	if (auto && len(names) != 1) || (!auto && len(names) != 2) || dbPath == "" {
		fmt.Fprintln(diag, usage)
		return 2
	}
	var files [2]string
	for i, p := range names {
		if p == "" {
			fmt.Fprintln(diag, usage)
			return 2
		}
		files[i], e = filepath.Abs(p)
		if e != nil {
			fmt.Fprintln(diag, e)
			return 2
		}
	}
	if auto {
		op, files[1], e = dropTarget(files[0])
		if e != nil {
			fmt.Fprintln(diag, e)
			return 2
		}
		if cache && op != "unpack" {
			fmt.Fprintln(diag, "--use-cache применяется при распаковке")
			return 2
		}
		if ignoreErrors && op != "unpack" {
			fmt.Fprintln(diag, "--ignore-errors применяется при распаковке")
			return 2
		}
	}
	dbPath, e = filepath.Abs(dbPath)
	if e != nil {
		return 2
	}
	src, dst := files[0], files[1]
	binary, folder := src, dst
	if op == "pack" {
		binary, folder = dst, src
	}
	ext := strings.ToLower(filepath.Ext(binary))
	if ext != ".cf" && ext != ".cfe" {
		fmt.Fprintln(diag, "Ожидается CF или CFE")
		return 2
	}
	if rel, err := filepath.Rel(folder, binary); err == nil && filepath.IsLocal(rel) {
		fmt.Fprintln(diag, "Разместите контейнер вне проекта")
		return 2
	}
	for _, p := range []string{src, dst} {
		if strings.EqualFold(p, dbPath) {
			fmt.Fprintln(diag, "Путь SQLite совпадает с входом или выходом")
			return 2
		}
	}
	if info, e := os.Lstat(src); e != nil || projectindex.IsLink(info) || info.IsDir() != (op == "pack") {
		fmt.Fprintln(diag, "Проверьте входной путь", src)
		return 2
	}
	createOnly := false
	if auto {
		info, err := os.Lstat(dst)
		switch {
		case errors.Is(err, os.ErrNotExist):
			createOnly = op == "unpack" && !force
		case err != nil:
			fmt.Fprintln(diag, err)
			return 2
		case projectindex.IsLink(info) || (op == "pack" && !info.Mode().IsRegular()) || (op == "unpack" && !info.IsDir()):
			fmt.Fprintln(diag, "Неподходящий тип назначения:", dst)
			return 2
		case !force:
			question := "Файл существует, перезаписать? y/n"
			if op == "unpack" {
				question = "Репозиторий существует, обновить? y/n"
			}
			fmt.Fprintln(diag, dst)
			yes, err := confirm(in, diag, question)
			if err != nil {
				fmt.Fprintln(diag, err)
				return 1
			}
			if !yes {
				if structured {
					json.NewEncoder(out).Encode(map[string]string{"event": "cancelled"})
				}
				return 0
			}
			force = true
		}
	} else if op == "pack" && !force {
		if _, e := os.Lstat(dst); !errors.Is(e, os.ErrNotExist) {
			fmt.Fprintln(diag, "Выходной файл уже существует или недоступен")
			return 2
		}
	}
	enginePath, e := codec.FindEngine(home)
	if e != nil {
		fmt.Fprintln(diag, e)
		return 3
	}
	db, e := projectindex.Open(dbPath)
	if e != nil {
		fmt.Fprintln(diag, e)
		return 5
	}
	defer db.Close()
	unlock, e := projectindex.Guard(ctx, db, true)
	if e != nil {
		fmt.Fprintln(diag, e)
		return 4
	}
	defer unlock()
	enc := json.NewEncoder(out)
	notify := func(stage string) {
		if structured {
			enc.Encode(map[string]string{"event": "progress", "stage": stage})
		}
	}
	notify(op)

	if op == "unpack" {
		if e = os.MkdirAll(filepath.Dir(dst), 0700); e != nil {
			fmt.Fprintln(diag, e)
			return 1
		}
		stats, e := importer.ApplyStream(ctx, importer.StreamOptions{
			DB:           db,
			DBPath:       dbPath,
			Folder:       folder,
			EnginePath:   enginePath,
			Container:    src,
			Ext:          ext,
			UseCache:     cache,
			CreateOnly:   createOnly,
			IgnoreErrors: ignoreErrors,
			Progress:     notify,
		})
		if e != nil {
			fmt.Fprintln(diag, e)
			if errors.Is(e, importer.ErrConflict) {
				return 4
			}
			if ctx.Err() != nil {
				return 6
			}
			return 3
		}
		if structured {
			enc.Encode(struct {
				Event string `json:"event"`
				importer.Stats
			}{"result", stats})
		} else {
			fmt.Fprintf(out, "Новых %d, изменено %d, удалено %d, пропущено %d, из кэша %d, сохранено локальных %d\n",
				stats.Created, stats.Changed, stats.Removed, stats.Skipped, stats.Cached, stats.Kept)
			if stats.SkippedErrors > 0 {
				for _, line := range stats.ErrorDetails {
					fmt.Fprintf(diag, "Ошибка при распаковке: %s. Файл пропущен.\n", line)
				}
				fmt.Fprintf(diag, "Внимание: пропущено ошибок декодирования: %d (часть метаданных может отсутствовать до полной распаковки без ошибок)\n", stats.SkippedErrors)
			}
		}
		return 0
	}

	// op == "pack"
	var pending bool
	if e = db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM unpack_project WHERE pending<>'')").Scan(&pending); e != nil || pending {
		fmt.Fprintln(diag, "Проверьте состояние SQLite и завершите прерванный импорт перед сборкой")
		return 4
	}
	_, kind, e := readConfiguration(folder)
	if e != nil {
		fmt.Fprintln(diag, e)
		return 3
	}
	if kind != ext {
		fmt.Fprintln(diag, "Тип проекта не соответствует запрошенному CF/CFE")
		return 3
	}
	project, e := os.OpenRoot(folder)
	if e != nil {
		fmt.Fprintln(diag, e)
		return 2
	}
	id, e := projectindex.FolderID(project)
	project.Close()
	if e != nil {
		fmt.Fprintln(diag, e)
		return 2
	}
	var partialErrors int
	var partialSummary string
	if e = db.QueryRowContext(ctx, "SELECT partial_errors,partial_summary FROM unpack_project WHERE root_id=?", id).Scan(&partialErrors, &partialSummary); e != nil && !errors.Is(e, sql.ErrNoRows) {
		fmt.Fprintln(diag, e)
		return 5
	}
	if partialErrors > 0 {
		warnMsg := fmt.Sprintf("Внимание: проект был распакован не полностью (пропущено ошибок: %d), часть метаданных может отсутствовать.", partialErrors)
		fmt.Fprintln(diag, warnMsg)
		if partialSummary != "" {
			fmt.Fprintln(diag, partialSummary)
		}
		if structured {
			enc.Encode(map[string]any{
				"event":          "warning",
				"message":        warnMsg,
				"partial_errors": partialErrors,
			})
		}
	}
	release, e := importer.Lock(id)
	if e != nil {
		fmt.Fprintln(diag, e)
		return 4
	}
	defer release()

	if e = os.MkdirAll(filepath.Dir(dst), 0700); e != nil {
		fmt.Fprintln(diag, e)
		return 1
	}
	tmpOut, e := os.CreateTemp(filepath.Dir(dst), ".bslunpack-out-*"+ext)
	if e != nil {
		fmt.Fprintln(diag, e)
		return 1
	}
	candidate := tmpOut.Name()
	tmpOut.Close()
	os.Remove(candidate) // ibcmd-rs bootstrap creates a fresh output file
	defer os.Remove(candidate)

	if e = codec.PackWithPlatform(ctx, enginePath, folder, candidate, dbPath, platform); e != nil {
		fmt.Fprintln(diag, e)
		if ctx.Err() != nil {
			return 6
		}
		return 3
	}
	if force {
		e = os.Rename(candidate, dst)
	} else {
		e = os.Link(candidate, dst)
	}
	if e != nil {
		fmt.Fprintln(diag, e)
		return 1
	}
	if structured {
		enc.Encode(struct {
			Event string `json:"event"`
			importer.Stats
		}{"result", importer.Stats{}})
	} else {
		fmt.Fprintln(out, dst)
	}
	return 0
}
