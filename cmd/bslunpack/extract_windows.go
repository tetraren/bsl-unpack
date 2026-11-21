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
)

func extract(ctx context.Context, args []string, out, diag io.Writer) int {
	if len(args) < 3 || args[0] == "" || args[1] == "" {
		fmt.Fprintln(diag, usage)
		return 2
	}
	var files []string
	var structured bool
	for _, arg := range args[2:] {
		switch {
		case arg == "--json-progress":
			structured = true
		case arg == "" || strings.HasPrefix(arg, "--"):
			fmt.Fprintln(diag, usage)
			return 2
		default:
			files = append(files, arg)
		}
	}
	if len(files) == 0 {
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
	cmdArgs := []string{"-B", "-X", "utf8", filepath.Join(runtime, "xml_codec.py"),
		"extract", source, result, scratch, filepath.Join(runtime, "engine", "ibcmd-rs.exe")}
	for _, file := range files {
		cmdArgs = append(cmdArgs, "--file="+file)
	}
	encoder := json.NewEncoder(out)
	if structured {
		encoder.Encode(map[string]string{"event": "progress", "stage": "extract"})
	}
	cmd := exec.CommandContext(ctx, filepath.Join(runtime, "python.exe"), cmdArgs...)
	cmd.Dir = scratch
	cmd.Env = append(os.Environ(), "TEMP="+scratch, "TMP="+scratch, "TMPDIR="+scratch)
	cmd.Stderr = diag
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(diag, err)
		if ctx.Err() != nil {
			return 6
		}
		return 3
	}
	if err := os.Rename(result, target); err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	if structured {
		encoder.Encode(map[string]any{"event": "result", "files": len(files), "target": target})
	} else {
		fmt.Fprintf(out, "Извлечено файлов: %d\n%s\n", len(files), target)
	}
	return 0
}
