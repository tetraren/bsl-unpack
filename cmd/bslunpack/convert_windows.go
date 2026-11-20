package main

import (
	"bsl-sync-client/projectindex"
	"bslunpack/internal/importer"
	"bufio"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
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
	var cache, force, structured bool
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
		case args[i] == "--use-cache" && (auto || op == "unpack"):
			cache = true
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
	if op == "pack" {
		var pending bool
		if e = db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM unpack_project WHERE pending<>'')").Scan(&pending); e != nil || pending {
			fmt.Fprintln(diag, "Проверьте состояние SQLite и завершите прерванный импорт перед сборкой")
			return 4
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
		release, e := importer.Lock(id)
		if e != nil {
			fmt.Fprintln(diag, e)
			return 4
		}
		defer release()
	}
	if e = os.MkdirAll(filepath.Dir(dst), 0700); e != nil {
		fmt.Fprintln(diag, e)
		return 1
	}
	tmp, e := os.MkdirTemp(filepath.Dir(dst), ".bslunpack-tmp-")
	if e != nil {
		fmt.Fprintln(diag, e)
		return 1
	}
	defer os.RemoveAll(tmp)
	enc := json.NewEncoder(out)
	notify := func(stage string) {
		if structured {
			enc.Encode(map[string]string{"event": "progress", "stage": stage})
		}
	}
	notify(op)
	candidate := filepath.Join(tmp, "xml")
	if op == "pack" {
		candidate = filepath.Join(tmp, "output"+ext)
	}
	runtime := filepath.Join(home, "codec")
	cmd := exec.CommandContext(ctx, filepath.Join(runtime, "python.exe"), "-B", "-X", "utf8", filepath.Join(runtime, "xml_codec.py"), op, src, candidate, tmp, filepath.Join(runtime, "engine", "ibcmd-rs.exe"), "--db", dbPath)
	cmd.Dir = tmp
	cmd.Env = append(os.Environ(), "TEMP="+tmp, "TMP="+tmp, "TMPDIR="+tmp)
	cmd.Stderr = diag
	if e = cmd.Run(); e != nil {
		fmt.Fprintln(diag, e)
		if ctx.Err() != nil {
			return 6
		}
		return 3
	}
	var stats importer.Stats
	if op == "unpack" {
		notify("index")
		id, _, err := readConfiguration(candidate)
		if err != nil {
			fmt.Fprintln(diag, err)
			return 3
		}
		if createOnly {
			e = os.Mkdir(dst, 0700)
		} else {
			e = os.MkdirAll(dst, 0700)
		}
		if e == nil {
			var i os.FileInfo
			i, e = os.Lstat(dst)
			if e == nil && projectindex.IsLink(i) {
				e = errors.New("папка проекта является ссылкой")
			}
		}
		if e == nil {
			stats, e = importer.Apply(ctx, db, dbPath, folder, candidate, ext+":"+id, cache)
		}
	} else if force {
		e = os.Rename(candidate, dst)
	} else {
		e = os.Link(candidate, dst)
	}
	if e != nil {
		fmt.Fprintln(diag, e)
		if errors.Is(e, importer.ErrConflict) {
			return 4
		}
		if ctx.Err() != nil {
			return 6
		}
		return 1
	}
	if structured {
		enc.Encode(struct {
			Event string `json:"event"`
			importer.Stats
		}{"result", stats})
	} else if op == "pack" {
		fmt.Fprintln(out, dst)
	} else {
		fmt.Fprintf(out, "Новых %d, изменено %d, удалено %d, пропущено %d, из кэша %d, сохранено локальных %d\n", stats.Created, stats.Changed, stats.Removed, stats.Skipped, stats.Cached, stats.Kept)
	}
	return 0
}
