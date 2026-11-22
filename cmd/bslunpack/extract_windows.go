package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"bsl-sync-client/projectindex"
	"bslunpack/internal/importer"
	"golang.org/x/sys/windows"
)

func exportXML(ctx context.Context, operation string, args []string, out, diag io.Writer) int {
	full := operation == "export-xml"
	if len(args) < 2 || args[0] == "" || args[1] == "" {
		fmt.Fprintln(diag, usage)
		return 2
	}
	var files []string
	var structured bool
	for _, arg := range args[2:] {
		switch {
		case arg == "--json-progress":
			structured = true
		case full || arg == "" || strings.HasPrefix(arg, "--"):
			fmt.Fprintln(diag, usage)
			return 2
		default:
			files = append(files, arg)
		}
	}
	if !full && len(files) == 0 {
		fmt.Fprintln(diag, usage)
		return 2
	}
	source, err := filepath.Abs(args[0])
	if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	ext := strings.ToLower(filepath.Ext(source))
	info, err := os.Lstat(source)
	if err != nil || !info.Mode().IsRegular() || projectindex.IsLink(info) || ext != ".cf" && ext != ".cfe" {
		fmt.Fprintln(diag, "Выберите обычный файл CF или CFE:", source)
		return 2
	}
	target, err := filepath.Abs(args[1])
	if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(diag, "Укажите новый каталог назначения:", target)
		return 2
	}
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0700); err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	scratch, err := os.MkdirTemp(parent, ".bslunpack-tmp-")
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	defer os.RemoveAll(scratch)
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	runtime := filepath.Join(filepath.Dir(exe), "codec")
	result := filepath.Join(scratch, "result")
	codecOp := "extract"
	if full {
		codecOp = "unpack"
	}
	cmdArgs := []string{"-B", "-X", "utf8", filepath.Join(runtime, "xml_codec.py"),
		codecOp, source, result, scratch, filepath.Join(runtime, "engine", "ibcmd-rs.exe")}
	for _, file := range files {
		cmdArgs = append(cmdArgs, "--file="+file)
	}
	encoder := json.NewEncoder(out)
	notify := func(stage string) {
		if structured {
			encoder.Encode(map[string]string{"event": "progress", "stage": stage})
		}
	}
	notify(operation)
	if full && structured {
		cmdArgs = append(cmdArgs, "--json-progress")
	}
	cmd := exec.CommandContext(ctx, filepath.Join(runtime, "python.exe"), cmdArgs...)
	cmd.Dir = scratch
	cmd.Env = append(os.Environ(), "TEMP="+scratch, "TMP="+scratch, "TMPDIR="+scratch)
	cmd.Stderr = diag
	if full && structured {
		cmd.Stdout = out
	}
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(diag, err)
		if ctx.Err() != nil {
			return 6
		}
		return 3
	}
	count := len(files)
	if full {
		notify("xml_check")
		count, err = importer.ValidateExport(ctx, result)
		if err == nil {
			var kind string
			_, kind, err = readConfiguration(result)
			if err == nil && kind != ext {
				err = errors.New("тип выгруженного проекта не соответствует контейнеру")
			}
		}
		if err != nil {
			fmt.Fprintln(diag, err)
			if ctx.Err() != nil {
				return 6
			}
			return 3
		}
		notify("xml_publish")
	}
	if ctx.Err() != nil {
		fmt.Fprintln(diag, ctx.Err())
		return 6
	}
	// Both directories are on the same volume. Never replace a concurrent destination.
	if err := windows.MoveFileEx(windows.StringToUTF16Ptr(result), windows.StringToUTF16Ptr(target), windows.MOVEFILE_WRITE_THROUGH); err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	if structured {
		encoder.Encode(map[string]any{"event": "result", "files": count, "target": target})
	} else {
		fmt.Fprintf(out, "Извлечено файлов: %d\n%s\n", count, target)
	}
	return 0
}
