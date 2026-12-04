package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"bsl-sync-client/projectindex"
	"bslunpack/internal/codec"
)

func validateExtractPaths(raw []string) ([]string, map[string]string, error) {
	selected := make(map[string]string, len(raw))
	ordered := make([]string, 0, len(raw))
	for _, p := range raw {
		norm := strings.ReplaceAll(p, "\\", "/")
		if norm == "" || strings.HasPrefix(norm, "/") || strings.Contains(norm, ":") {
			return nil, nil, fmt.Errorf("недопустимый относительный путь: %s", p)
		}
		parts := strings.Split(norm, "/")
		for _, part := range parts {
			if part == "" || part == "." || part == ".." ||
				strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") ||
				strings.ContainsAny(part, `<>:"|?*`) ||
				!filepath.IsLocal(part) {
				return nil, nil, fmt.Errorf("недопустимый относительный путь: %s", p)
			}
		}
		key := strings.ToLower(norm)
		if key == "configdumpinfo.xml" {
			return nil, nil, errors.New("ConfigDumpInfo.xml создаётся при полной распаковке.")
		}
		if _, dup := selected[key]; dup {
			return nil, nil, fmt.Errorf("повторяющийся путь: %s", p)
		}
		selected[key] = norm
		ordered = append(ordered, norm)
	}
	return ordered, selected, nil
}

func exportXML(ctx context.Context, operation string, args []string, out, diag io.Writer) int {
	full := operation == "export-xml"
	if len(args) < 2 || args[0] == "" || args[1] == "" {
		fmt.Fprintln(diag, usage)
		return 2
	}
	var files []string
	var structured, ignoreErrors bool
	for _, arg := range args[2:] {
		switch {
		case arg == "--json-progress":
			structured = true
		case arg == "--ignore-errors" && full:
			ignoreErrors = true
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
	if err != nil || !info.Mode().IsRegular() || projectindex.IsLink(info) || (ext != ".cf" && ext != ".cfe") {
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

	var onlyList []string
	var selectedMap map[string]string
	if !full {
		onlyList, selectedMap, err = validateExtractPaths(files)
		if err != nil {
			fmt.Fprintln(diag, err)
			return 3
		}
	}

	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	enginePath, err := codec.FindEngine(filepath.Dir(exe))
	if err != nil {
		fmt.Fprintln(diag, err)
		return 3
	}

	encoder := json.NewEncoder(out)
	notify := func(stage string) {
		if structured {
			encoder.Encode(map[string]string{"event": "progress", "stage": stage})
		}
	}
	notify(operation)

	if full {
		notify("xml_prepare")
	}
	viewPath, versions, cleanupView, err := codec.AdaptContainer(ctx, source)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 3
	}
	defer cleanupView()

	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	if err := os.Mkdir(target, 0700); err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	succeeded := false
	defer func() {
		if !succeeded {
			os.RemoveAll(target)
		}
	}()

	if full {
		notify("xml_write")
	}

	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()

	var (
		mu          sync.Mutex
		createdDirs = make(map[string]struct{}, 1024)
		folded      = make(map[string]string, 1024)
		written     = make(map[string]struct{}, len(onlyList))
		metaObjects = make(map[string]*codec.MetaObjectInfo)
		hasDumpInfo atomic.Bool
		fileCount   atomic.Int64
		firstErr    error
		errOnce     sync.Once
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
		if err := os.MkdirAll(filepath.Join(target, filepath.FromSlash(relParent)), 0700); err != nil {
			return err
		}
		mu.Lock()
		createdDirs[relParent] = struct{}{}
		mu.Unlock()
		return nil
	}

	writeEntry := func(rel string, data []byte) error {
		if !full {
			if _, want := selectedMap[strings.ToLower(rel)]; !want {
				return nil
			}
		}
		upper := strings.ToUpper(rel)
		mu.Lock()
		if prev, dup := folded[upper]; dup && prev != rel {
			mu.Unlock()
			return fmt.Errorf("коллизия пути %s", rel)
		}
		folded[upper] = rel
		mu.Unlock()

		fixed, err := codec.FixDocumentFormXML(rel, data)
		if err != nil {
			return err
		}
		if full && len(versions) > 0 {
			if mInfo, ok := codec.ParseMetaDataObject(rel, fixed); ok {
				mu.Lock()
				metaObjects[rel] = mInfo
				mu.Unlock()
			}
		}
		if err := ensureDir(path.Dir(rel)); err != nil {
			return err
		}
		abs := filepath.Join(target, filepath.FromSlash(rel))
		if err := os.WriteFile(abs, fixed, 0600); err != nil {
			return err
		}
		if rel == "ConfigDumpInfo.xml" {
			hasDumpInfo.Store(true)
		}
		if !full {
			mu.Lock()
			written[strings.ToLower(rel)] = struct{}{}
			mu.Unlock()
		}
		fileCount.Add(1)
		return nil
	}

	type job struct {
		rel  string
		data []byte
	}
	workers := runtime.GOMAXPROCS(0)
	if workers < 2 {
		workers = 2
	}
	ch := make(chan job, workers*4)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range ch {
				if getErr() != nil {
					continue
				}
				if err := writeEntry(j.rel, j.data); err != nil {
					setErr(err)
				}
			}
		}()
	}

	report, streamErr := codec.StreamExportWithOptions(streamCtx, enginePath, viewPath, codec.StreamExportOptions{
		OnlyFiles:    onlyList,
		IgnoreErrors: ignoreErrors,
	}, func(rel string, data []byte) error {
		if getErr() != nil {
			return getErr()
		}
		if full && len(versions) > 0 && rel == "ConfigDumpInfo.xml" {
			return nil
		}
		ch <- job{rel: rel, data: data}
		return nil
	})
	close(ch)
	wg.Wait()

	if err := getErr(); err != nil {
		fmt.Fprintln(diag, err)
		if ctx.Err() != nil {
			return 6
		}
		return 3
	}
	if streamErr != nil {
		fmt.Fprintln(diag, streamErr)
		if ctx.Err() != nil {
			return 6
		}
		return 3
	}

	if full {
		notify("xml_finalize")
		if len(versions) > 0 {
			invBytes, err := codec.BuildExtensionConfigDumpInfo(report.Export.Storage.Entries, versions, metaObjects)
			if err != nil {
				fmt.Fprintln(diag, err)
				return 3
			}
			if err := writeEntry("ConfigDumpInfo.xml", invBytes); err != nil {
				fmt.Fprintln(diag, err)
				return 3
			}
		}
		notify("xml_check")
		if !hasDumpInfo.Load() {
			fmt.Fprintln(diag, "в полной выгрузке отсутствует ConfigDumpInfo.xml")
			return 3
		}
		_, kind, err := readConfiguration(target)
		if err != nil {
			fmt.Fprintln(diag, err)
			return 3
		}
		if kind != ext {
			fmt.Fprintln(diag, "тип выгруженного проекта не соответствует контейнеру")
			return 3
		}
		notify("xml_publish")
	} else {
		for _, want := range onlyList {
			if _, ok := written[strings.ToLower(want)]; !ok {
				fmt.Fprintln(diag, "Выгрузка не создала файл:", want)
				return 3
			}
		}
	}

	if ctx.Err() != nil {
		fmt.Fprintln(diag, ctx.Err())
		return 6
	}
	succeeded = true
	count := int(fileCount.Load())
	var errorDetails []string
	for i, se := range report.SkippedErrors {
		if i >= 50 {
			break
		}
		line := strings.TrimSpace(se.Message)
		if line == "" {
			line = se.LogicalName
		} else if se.LogicalName != "" && !strings.Contains(line, `\`) && !strings.Contains(line, `/`) && !strings.Contains(line, se.LogicalName) {
			line = fmt.Sprintf("%s: %s", se.LogicalName, line)
		}
		errorDetails = append(errorDetails, line)
	}
	if structured {
		res := map[string]any{"event": "result", "files": count, "target": target}
		if len(report.SkippedErrors) > 0 {
			res["skipped_errors"] = len(report.SkippedErrors)
			res["error_details"] = errorDetails
		}
		encoder.Encode(res)
	} else {
		fmt.Fprintf(out, "Извлечено файлов: %d\n%s\n", count, target)
		if len(report.SkippedErrors) > 0 {
			for _, line := range errorDetails {
				fmt.Fprintf(diag, "Ошибка при распаковке: %s. Файл пропущен.\n", line)
			}
			fmt.Fprintf(diag, "Внимание: пропущено ошибок декодирования: %d (часть метаданных может отсутствовать)\n", len(report.SkippedErrors))
		}
	}
	return 0
}
