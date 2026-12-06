package main

import (
	"bsl-sync-client/projectindex"
	"bslunpack/internal/codec"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func patchCommand(ctx context.Context, args []string, out, diag io.Writer) int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	home := filepath.Dir(exe)

	var names []string
	var listFile, mergeSettings, platform string
	var force, structured bool
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--list-file" && i+1 < len(args):
			i++
			listFile = args[i]
			if listFile == "" || strings.HasPrefix(listFile, "--") {
				fmt.Fprintln(diag, usage)
				return 2
			}
		case strings.HasPrefix(args[i], "--list-file=") && len(args[i]) > 12:
			listFile = strings.TrimPrefix(args[i], "--list-file=")
		case args[i] == "--merge-settings" && i+1 < len(args):
			i++
			mergeSettings = args[i]
			if mergeSettings == "" || strings.HasPrefix(mergeSettings, "--") {
				fmt.Fprintln(diag, usage)
				return 2
			}
		case strings.HasPrefix(args[i], "--merge-settings=") && len(args[i]) > 17:
			mergeSettings = strings.TrimPrefix(args[i], "--merge-settings=")
		case args[i] == "--platform" && i+1 < len(args):
			i++
			platform = args[i]
			if platform == "" || strings.HasPrefix(platform, "--") {
				fmt.Fprintln(diag, usage)
				return 2
			}
		case strings.HasPrefix(args[i], "--platform=") && len(args[i]) > 11:
			platform = strings.TrimPrefix(args[i], "--platform=")
		case args[i] == "--force":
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
	if len(names) != 2 || listFile == "" {
		fmt.Fprintln(diag, usage)
		return 2
	}

	folder, err := filepath.Abs(names[0])
	if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	dst, err := filepath.Abs(names[1])
	if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	listFile, err = filepath.Abs(listFile)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	if mergeSettings != "" {
		mergeSettings, err = filepath.Abs(mergeSettings)
		if err != nil {
			fmt.Fprintln(diag, err)
			return 2
		}
	}

	info, err := os.Lstat(folder)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	if projectindex.IsLink(info) || !info.IsDir() {
		fmt.Fprintln(diag, "ожидается каталог XML-выгрузки конфигурации")
		return 2
	}
	_, ext, err := readConfiguration(folder)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	if !strings.EqualFold(filepath.Ext(dst), ext) {
		fmt.Fprintf(diag, "ожидается выходной файл с расширением %s\n", ext)
		return 2
	}
	if listInfo, err := os.Stat(listFile); err != nil || listInfo.IsDir() {
		fmt.Fprintln(diag, "файл со списком изменений недоступен:", listFile)
		return 2
	}
	if !force {
		if _, err := os.Lstat(dst); err == nil {
			fmt.Fprintf(diag, "файл уже существует (используйте --force для перезаписи): %s\n", dst)
			return 1
		}
		if mergeSettings != "" {
			if _, err := os.Lstat(mergeSettings); err == nil {
				fmt.Fprintf(diag, "файл уже существует (используйте --force для перезаписи): %s\n", mergeSettings)
				return 1
			}
		}
	}

	enginePath, err := codec.FindEngine(home)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 3
	}

	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	if mergeSettings != "" {
		if err := os.MkdirAll(filepath.Dir(mergeSettings), 0700); err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
	}

	tmpOut, err := os.CreateTemp(filepath.Dir(dst), ".bslunpack-patch-*"+ext)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	candidate := tmpOut.Name()
	tmpOut.Close()
	os.Remove(candidate)
	defer os.Remove(candidate)

	var mergeCandidate string
	if mergeSettings != "" {
		tmpMerge, err := os.CreateTemp(filepath.Dir(mergeSettings), ".bslunpack-merge-*.xml")
		if err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
		mergeCandidate = tmpMerge.Name()
		tmpMerge.Close()
		os.Remove(mergeCandidate)
		defer os.Remove(mergeCandidate)
	}

	enc := json.NewEncoder(out)
	if structured {
		enc.Encode(map[string]any{"event": "progress", "stage": "patch"})
	}

	usedPlatform, err := codec.Patch(ctx, enginePath, folder, candidate, listFile, mergeCandidate, platform)
	if err != nil {
		fmt.Fprintln(diag, err)
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return 6
		}
		return 3
	}

	if err := commitTempFile(candidate, dst, force); err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	if mergeSettings != "" {
		if err := commitTempFile(mergeCandidate, mergeSettings, force); err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
	}

	if structured {
		enc.Encode(map[string]any{
			"event":          "result",
			"output":         dst,
			"merge_settings": mergeSettings,
			"platform":       usedPlatform,
		})
	} else {
		fmt.Fprintln(out, dst)
		if mergeSettings != "" {
			fmt.Fprintln(out, mergeSettings)
		}
	}
	return 0
}

func commitTempFile(tmpPath, dst string, force bool) error {
	if force {
		return os.Rename(tmpPath, dst)
	}
	return os.Link(tmpPath, dst)
}
