package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"bsl-sync-client/projectindex"
)

const usage = "bslunpack <CF/CFE> [--use-cache] [--ignore-errors] [--force]\nbslunpack <папка проекта> [--force]\nРезультат создаётся рядом с исходным файлом или папкой.\nbslunpack unpack <CF/CFE> <проект> [--use-cache] [--ignore-errors]\nbslunpack pack <проект> <CF/CFE> [--platform <версия>] [--force]\nbslunpack patch <проект> <CF/CFE> --list-file <файл> [--merge-settings <файл>] [--platform <версия>] [--force]\nbslunpack reindex <проект>\nОбщие ключи: --db <SQLite> --json-progress\nbslunpack export-xml <CF/CFE> <новая папка> [--ignore-errors] [--json-progress]\nbslunpack extract <CF/CFE> <новая папка> <путь файла>... [--json-progress]"

func run(ctx context.Context, args []string, in io.Reader, out, diagnostics io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(diagnostics, usage)
		return 2
	}
	if args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(out, usage)
		return 0
	}
	if args[0] == "extract" || args[0] == "export-xml" {
		return exportXML(ctx, args[0], args[1:], out, diagnostics)
	}
	if args[0] == "patch" {
		return patchCommand(ctx, args[1:], out, diagnostics)
	}
	if args[0] != "reindex" {
		return convert(ctx, args, in, out, diagnostics)
	}
	var dbPath, folder string
	structured := false
	for i := 1; i < len(args); i++ {
		switch {
		case args[i] == "--json-progress":
			structured = true
		case args[i] == "--db" && i+1 < len(args):
			i++
			dbPath = args[i]
			if dbPath == "" || strings.HasPrefix(dbPath, "--") {
				fmt.Fprintln(diagnostics, usage)
				return 2
			}
		case strings.HasPrefix(args[i], "--db=") && len(args[i]) > 5:
			dbPath = strings.TrimPrefix(args[i], "--db=")
		case strings.HasPrefix(args[i], "-") || folder != "":
			fmt.Fprintln(diagnostics, usage)
			return 2
		default:
			folder = args[i]
		}
	}
	if folder == "" {
		fmt.Fprintln(diagnostics, usage)
		return 2
	}
	if dbPath == "" {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(diagnostics, err)
			return 5
		}
		dbPath = filepath.Join(filepath.Dir(exe), "bsl-sync-data", "sync.db")
	}
	db, err := projectindex.Open(dbPath)
	if err != nil {
		fmt.Fprintln(diagnostics, err)
		return 5
	}
	defer db.Close()
	enc := json.NewEncoder(out)
	if structured {
		if err := enc.Encode(map[string]string{"event": "start", "operation": "reindex"}); err != nil {
			return 1
		}
	}
	stats, err := projectindex.Reindex(ctx, db, folder, dbPath)
	if err != nil {
		fmt.Fprintln(diagnostics, err)
		if errors.Is(err, context.Canceled) {
			return 6
		}
		return 1
	}
	if structured {
		if err := enc.Encode(struct {
			Event string `json:"event"`
			projectindex.Stats
		}{"result", stats}); err != nil {
			return 1
		}
	} else {
		fmt.Fprintf(out, "Проверено файлов: %d, прочитано байт: %d, обновлено записей: %d, пропавших: %d\n", stats.Files, stats.Bytes, stats.Updated, stats.Removed)
	}
	return 0
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
