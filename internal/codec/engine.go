package codec

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"bsl-sync-client/projectindex"
)

// ExportReport is the JSON summary emitted by ibcmd-rs cf export.
type ExportReport struct {
	OK     bool `json:"ok"`
	Export struct {
		Storage struct {
			Entries []ReportEntry `json:"entries"`
		} `json:"storage"`
	} `json:"export"`
	Errors []struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	SkippedErrors []SkippedEntryError `json:"-"`
}

// SkippedEntryError describes one corrupt/failed storage entry skipped under --ignore-errors.
type SkippedEntryError struct {
	LogicalName string `json:"logical_name"`
	Message     string `json:"message"`
}

// EntryClass distinguishes supported entries, skippable data errors, and unsupported formats.
type EntryClass int

const (
	EntrySupported EntryClass = iota
	EntryDataError
	EntryUnsupportedFormat
)

// ClassifyReportEntry separates genuine per-entry data/stream errors (skippable
// under --ignore-errors) from unsupported format/schema refusals (never skipped).
func ClassifyReportEntry(entry ReportEntry) EntryClass {
	if entry.Disposition == "supported" ||
		entry.LogicalName == "root" ||
		entry.LogicalName == "version" ||
		entry.LogicalName == "versions" {
		return EntrySupported
	}
	lower := strings.ToLower(entry.Message)
	unsupportedMarkers := []string{
		"unsupported container revision",
		"unknown layout",
		"has no known place in",
		"unsupported",
		"family_unrecognized",
		"no legacy family decoder recognized",
		"legacy_option_none",
		"object_code_missing",
		"owner_graph_fields",
		"owner_graph_owned_child",
		"canonical_empty_family",
		"opaque_asset_not_emitted",
		"opaquechoiceparameterlinks",
		"opaquedcsformattributesconditionalappearance",
	}
	for _, marker := range unsupportedMarkers {
		if strings.Contains(lower, marker) {
			return EntryUnsupportedFormat
		}
	}
	if entry.Disposition == "failed" {
		return EntryDataError
	}
	return EntryUnsupportedFormat
}

// StreamExportOptions controls streaming export behavior.
type StreamExportOptions struct {
	OnlyFiles    []string
	IgnoreErrors bool
	Platform     string
}

const (
	DefaultPlatform = "8.3.27"
	Platform851     = "8.5.1"
)

// DetectPlatform inspects Configuration.xml's root MetaDataObject version attribute
// using the same rule as ibcmd-rs: XML 2.21 maps to 8.5.1, otherwise 8.3.27.
func DetectPlatform(sourceDir string) string {
	f, err := os.Open(filepath.Join(sourceDir, "Configuration.xml"))
	if err != nil {
		return DefaultPlatform
	}
	defer f.Close()
	dec := xml.NewDecoder(f)
	for {
		tok, err := dec.Token()
		if err != nil {
			return DefaultPlatform
		}
		if start, ok := tok.(xml.StartElement); ok {
			for _, attr := range start.Attr {
				if attr.Name.Local == "version" {
					if strings.TrimSpace(attr.Value) == "2.21" {
						return Platform851
					}
					return DefaultPlatform
				}
			}
			return DefaultPlatform
		}
	}
}

// ResolvePlatform returns override when explicitly set, otherwise detects the
// platform from sourceDir's Configuration.xml.
func ResolvePlatform(sourceDir, override string) string {
	if trimmed := strings.TrimSpace(override); trimmed != "" {
		return trimmed
	}
	return DetectPlatform(sourceDir)
}

// ReportEntry is one storage entry from ibcmd-rs's export report.
type ReportEntry struct {
	LogicalName string   `json:"logical_name"`
	Disposition string   `json:"disposition"`
	Outputs     []string `json:"outputs"`
	Message     string   `json:"message"`
}

var (
	uuidPattern   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	form59Pattern = regexp.MustCompile(`^\{4,\s*\{59,`)
)

// FindEngine locates ibcmd-rs.exe relative to the bslunpack.exe directory.
func FindEngine(exeDir string) (string, error) {
	candidates := []string{
		filepath.Join(exeDir, "ibcmd-rs.exe"),
		filepath.Join(exeDir, "codec", "engine", "ibcmd-rs.exe"),
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("не найден ibcmd-rs.exe рядом с программой (%s)", exeDir)
}

// AdaptContainer validates a CF/CFE container in parallel across CPU cores and
// normalizes 8.5.1 form panels / historical versions if required.
// When no edits are needed (the common fast path), viewPath == srcPath and no
// temporary file is created.
func AdaptContainer(ctx context.Context, srcPath string) (viewPath string, versions map[string][]byte, cleanup func(), err error) {
	cleanup = func() {}
	f, err := os.Open(srcPath)
	if err != nil {
		return "", nil, cleanup, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return "", nil, cleanup, err
	}
	member, err := LastMember(f, stat.Size())
	if err != nil {
		return "", nil, cleanup, err
	}
	_, isCFE := member.Entries["configinfo"]
	ext := strings.ToLower(filepath.Ext(srcPath))
	if isCFE != (ext == ".cfe") {
		return "", nil, cleanup, errors.New("расширение файла не соответствует типу конфигурации")
	}
	if !isCFE {
		for _, req := range []string{"root", "versions", "version"} {
			if _, ok := member.Entries[req]; !ok {
				return "", nil, cleanup, errors.New("неполный CF")
			}
		}
	}

	edits := make(map[string][]byte)
	var manifest []BraceNode
	var manifestItems []BraceNode

	if isCFE {
		cfgBlob := member.Entries["configinfo"].Blob
		rawCfg, err := cfgBlob.Inflate(f, 64<<20)
		if err != nil {
			return "", nil, cleanup, err
		}
		manifest, err = DecodeBrace(rawCfg)
		if err != nil {
			return "", nil, cleanup, err
		}
		if len(manifest) == 0 {
			return "", nil, cleanup, errors.New("неполный configinfo")
		}
		var ok bool
		manifestItems, ok = manifest[len(manifest)-1].([]BraceNode)
		if !ok || len(manifestItems) == 0 {
			return "", nil, cleanup, errors.New("неполный configinfo")
		}
		countStr, _ := manifestItems[0].(string)
		count, err := strconv.Atoi(countStr)
		if err != nil || len(manifestItems) != 1+count*2 {
			return "", nil, cleanup, errors.New("неполный configinfo")
		}
		versions = make(map[string][]byte, count)
		for i := 1; i < len(manifestItems); i += 2 {
			kStr, _ := manifestItems[i].(string)
			vStr, _ := manifestItems[i+1].(string)
			key := strings.ToLower(strings.Trim(kStr, `"`))
			digest, err := base64.StdEncoding.DecodeString(vStr)
			if err != nil {
				return "", nil, cleanup, fmt.Errorf("повреждён configinfo: %w", err)
			}
			versions[key] = digest
		}
		if len(versions) != count || len(versions) != len(member.Entries)-1 {
			return "", nil, cleanup, errors.New("не совпадает состав configinfo и CFE")
		}
		for name := range versions {
			if _, ok := member.Entries[name]; !ok {
				return "", nil, cleanup, errors.New("не совпадает состав configinfo и CFE")
			}
		}
		// Verify SHA-1 of compressed CFE entries in parallel.
		if err := verifyCFEDigestsParallel(ctx, f, member, versions); err != nil {
			return "", nil, cleanup, err
		}
	} else {
		verBlob := member.Entries["versions"].Blob
		rawVer, err := verBlob.Inflate(f, 64<<20)
		if err != nil {
			return "", nil, cleanup, err
		}
		rows, err := DecodeBrace(rawVer)
		if err != nil {
			return "", nil, cleanup, err
		}
		if len(rows) == 0 {
			return "", nil, cleanup, errors.New("неподдерживаемый формат списка versions")
		}
		info, ok := rows[0].([]BraceNode)
		if !ok || len(info) < 2 {
			return "", nil, cleanup, errors.New("неподдерживаемый формат списка versions")
		}
		verTag, _ := info[0].(string)
		countStr, _ := info[1].(string)
		count, err := strconv.Atoi(countStr)
		if verTag != "1" || err != nil || len(info) != 2+count*2 {
			return "", nil, cleanup, errors.New("неподдерживаемый формат списка versions")
		}
		kept := make([]BraceNode, 0, len(info)-2)
		for i := 2; i < len(info); i += 2 {
			nameNode := info[i]
			verNode := info[i+1]
			nameStr, _ := nameNode.(string)
			key := strings.ToLower(strings.Trim(nameStr, `"`))
			if key == "" {
				kept = append(kept, nameNode, verNode)
			} else if _, exists := member.Entries[key]; exists {
				kept = append(kept, nameNode, verNode)
			} else if !uuidPattern.MatchString(key) {
				return "", nil, cleanup, fmt.Errorf("некорректный UUID в versions: %s", key)
			}
		}
		if len(kept) != len(info)-2 {
			rebuilt := make([]BraceNode, 0, 2+len(kept))
			rebuilt = append(rebuilt, "1", strconv.Itoa(len(kept)/2))
			rebuilt = append(rebuilt, kept...)
			deflated, err := RawDeflate(EncodeBrace([]BraceNode{rebuilt}))
			if err != nil {
				return "", nil, cleanup, err
			}
			edits["versions"] = deflated
		}
	}

	// Inspect *.0 blobs for 8.5.1 form panels in parallel.
	formEdits, err := normalizeFormsParallel(ctx, f, member)
	if err != nil {
		return "", nil, cleanup, err
	}
	for k, v := range formEdits {
		edits[k] = v
	}

	if len(edits) == 0 {
		return srcPath, versions, cleanup, nil
	}

	if isCFE {
		for i := 1; i < len(manifestItems); i += 2 {
			kStr, _ := manifestItems[i].(string)
			key := strings.ToLower(strings.Trim(kStr, `"`))
			if patch, ok := edits[key]; ok {
				sum := sha1.Sum(patch)
				manifestItems[i+1] = base64.StdEncoding.EncodeToString(sum[:])
			}
		}
		deflatedCfg, err := RawDeflate(EncodeBrace(manifest))
		if err != nil {
			return "", nil, cleanup, err
		}
		edits["configinfo"] = deflatedCfg
	}

	tmpFile, err := os.CreateTemp("", "bslunpack-view-*"+ext)
	if err != nil {
		return "", nil, cleanup, err
	}
	tmpPath := tmpFile.Name()
	if err := member.Rewrite(f, tmpFile, edits); err != nil {
		tmpFile.Close()
		os.Remove(tmpPath)
		return "", nil, cleanup, err
	}
	if err := tmpFile.Close(); err != nil {
		os.Remove(tmpPath)
		return "", nil, cleanup, err
	}
	return tmpPath, versions, func() { os.Remove(tmpPath) }, nil
}

func verifyCFEDigestsParallel(ctx context.Context, r io.ReaderAt, member *Member, versions map[string][]byte) error {
	keys := make([]string, 0, len(versions))
	for k := range versions {
		keys = append(keys, k)
	}
	workers := runtime.GOMAXPROCS(0)
	if workers > len(keys) {
		workers = len(keys)
	}
	if workers < 1 {
		return nil
	}
	ch := make(chan string, len(keys))
	for _, k := range keys {
		ch <- k
	}
	close(ch)
	var firstErr error
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 64<<10)
			for name := range ch {
				if ctx.Err() != nil {
					return
				}
				mu.Lock()
				failed := firstErr != nil
				mu.Unlock()
				if failed {
					return
				}
				entry := member.Entries[name]
				h := sha1.New()
				if _, err := io.CopyBuffer(h, entry.Blob.Reader(r), buf); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
				if !bytes.Equal(h.Sum(nil), versions[name]) {
					mu.Lock()
					if firstErr == nil {
						firstErr = errors.New("неверная контрольная сумма CFE: " + name)
					}
					mu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}

func normalizeFormsParallel(ctx context.Context, r io.ReaderAt, member *Member) (map[string][]byte, error) {
	var candidates []string
	for name := range member.Entries {
		if strings.HasSuffix(name, ".0") {
			candidates = append(candidates, name)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	workers := runtime.GOMAXPROCS(0)
	if workers > len(candidates) {
		workers = len(candidates)
	}
	ch := make(chan string, len(candidates))
	for _, name := range candidates {
		ch <- name
	}
	close(ch)
	edits := make(map[string][]byte)
	var firstErr error
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for name := range ch {
				if ctx.Err() != nil {
					return
				}
				mu.Lock()
				failed := firstErr != nil
				mu.Unlock()
				if failed {
					return
				}
				blob := member.Entries[name].Blob
				prefix, err := blob.InflatePrefix(r, 12)
				if err != nil {
					// Non-deflate or binary asset (.0 can be PNG/subcontainer): skip cleanly.
					continue
				}
				trimmed := bytes.TrimPrefix(prefix, utf8BOM)
				if !bytes.HasPrefix(trimmed, []byte("{4,")) {
					continue
				}
				data, err := blob.Inflate(r, maxForm)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
				if !form59Pattern.Match(bytes.TrimPrefix(data, utf8BOM)) {
					continue
				}
				fixed, changed, err := NormalizeForm851(data)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
				if changed {
					deflated, err := RawDeflate(fixed)
					if err != nil {
						mu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						mu.Unlock()
						return
					}
					mu.Lock()
					edits[name] = deflated
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return edits, ctx.Err()
}

// StreamExport runs `ibcmd-rs cf export --stream-stdout` in strict fail-closed mode.
func StreamExport(
	ctx context.Context,
	enginePath string,
	containerPath string,
	onlyFiles []string,
	onFile func(relPath string, data []byte) error,
) (*ExportReport, error) {
	return StreamExportWithOptions(ctx, enginePath, containerPath, StreamExportOptions{
		OnlyFiles: onlyFiles,
	}, onFile)
}

// StreamExportWithOptions runs `ibcmd-rs cf export --stream-stdout` and delivers
// every exported file directly from stdout into onFile without writing any
// temporary files to disk. When opts.IgnoreErrors is true, genuine per-entry
// data errors (e.g. corrupt deflate stream) are recorded in report.SkippedErrors
// instead of failing the export, while unsupported formats remain fail-closed.
func StreamExportWithOptions(
	ctx context.Context,
	enginePath string,
	containerPath string,
	opts StreamExportOptions,
	onFile func(relPath string, data []byte) error,
) (*ExportReport, error) {
	platform := strings.TrimSpace(opts.Platform)
	if platform == "" {
		platform = Platform851
	}
	args := []string{"cf", "export", containerPath, "_stream", "--platform", platform, "--stream-stdout"}
	for _, rel := range opts.OnlyFiles {
		args = append(args, "--only-file", rel)
	}
	cmd := exec.CommandContext(ctx, enginePath, args...)
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	br := bufio.NewReaderSize(stdout, 1<<20)
	var report *ExportReport
	var streamErr error
	var hdr [12]byte

	for {
		tag, err := br.ReadByte()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			streamErr = fmt.Errorf("ошибка чтения потока декодера: %w", err)
			break
		}
		switch tag {
		case 1: // File frame: [u32 path_len][path][u64 data_len][data]
			if _, err := io.ReadFull(br, hdr[:4]); err != nil {
				streamErr = fmt.Errorf("оборван заголовок пути в потоке декодера: %w", err)
				break
			}
			pathLen := binary.LittleEndian.Uint32(hdr[:4])
			if pathLen == 0 || pathLen > 32768 {
				streamErr = fmt.Errorf("недопустимая длина пути в потоке: %d", pathLen)
				break
			}
			pathBuf := make([]byte, pathLen)
			if _, err := io.ReadFull(br, pathBuf); err != nil {
				streamErr = fmt.Errorf("оборван путь в потоке декодера: %w", err)
				break
			}
			if _, err := io.ReadFull(br, hdr[:8]); err != nil {
				streamErr = fmt.Errorf("оборвана длина файла в потоке декодера: %w", err)
				break
			}
			dataLen := binary.LittleEndian.Uint64(hdr[:8])
			if dataLen > 512<<20 {
				streamErr = fmt.Errorf("слишком большой файл в потоке (%d байт): %s", dataLen, string(pathBuf))
				break
			}
			data := make([]byte, dataLen)
			if _, err := io.ReadFull(br, data); err != nil {
				streamErr = fmt.Errorf("оборвано содержимое %s: %w", string(pathBuf), err)
				break
			}
			if err := onFile(string(pathBuf), data); err != nil {
				streamErr = err
				break
			}
		case 2: // Report frame: [u32 json_len][json]
			if _, err := io.ReadFull(br, hdr[:4]); err != nil {
				streamErr = fmt.Errorf("оборван заголовок отчёта декодера: %w", err)
				break
			}
			jsonLen := binary.LittleEndian.Uint32(hdr[:4])
			if jsonLen > 256<<20 {
				streamErr = fmt.Errorf("слишком большой отчёт декодера: %d", jsonLen)
				break
			}
			jsonBuf := make([]byte, jsonLen)
			if _, err := io.ReadFull(br, jsonBuf); err != nil {
				streamErr = fmt.Errorf("оборван отчёт декодера: %w", err)
				break
			}
			var rep ExportReport
			if err := json.Unmarshal(jsonBuf, &rep); err != nil {
				streamErr = fmt.Errorf("некорректный JSON-отчёт декодера: %w", err)
				break
			}
			report = &rep
		default:
			streamErr = fmt.Errorf("неизвестный тип фрейма декодера: %d", tag)
		}
		if streamErr != nil {
			break
		}
	}

	if streamErr != nil {
		// Drain or kill child process cleanly.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, streamErr
	}
	waitErr := cmd.Wait()
	if report == nil && len(stderrBuf.Bytes()) > 0 {
		report = parseReportFromStderr(stderrBuf.Bytes())
	}
	if report == nil {
		return nil, formatEngineError(nil, stderrBuf.Bytes(), waitErr)
	}

	var unsupported []ReportEntry
	var dataErrors []ReportEntry
	for _, entry := range report.Export.Storage.Entries {
		switch ClassifyReportEntry(entry) {
		case EntryUnsupportedFormat:
			unsupported = append(unsupported, entry)
		case EntryDataError:
			dataErrors = append(dataErrors, entry)
		}
	}

	if !opts.IgnoreErrors {
		if len(unsupported) > 0 {
			return nil, formatUnsupportedError(unsupported, false)
		}
		if len(dataErrors) > 0 {
			baseErr := formatEngineError(report, stderrBuf.Bytes(), waitErr)
			return nil, fmt.Errorf("%w\nМожно повторить с ключом --ignore-errors для пропуска повреждённых записей (часть метаданных может отсутствовать).", baseErr)
		}
		if waitErr != nil || !report.OK {
			return nil, formatEngineError(report, stderrBuf.Bytes(), waitErr)
		}
		return report, nil
	}

	// --ignore-errors: skip ONLY genuine per-entry data errors, NEVER unsupported format.
	if len(unsupported) > 0 {
		return nil, formatUnsupportedError(unsupported, true)
	}
	for _, topErr := range report.Errors {
		if topErr.Code != "" && topErr.Code != "entry_export_failed" {
			return nil, formatEngineError(report, stderrBuf.Bytes(), waitErr)
		}
	}
	if !report.OK && len(dataErrors) == 0 {
		return nil, formatEngineError(report, stderrBuf.Bytes(), waitErr)
	}
	for _, entry := range dataErrors {
		msg := strings.TrimSpace(entry.Message)
		if msg == "" {
			msg = "ошибка декодирования записи " + entry.LogicalName
		}
		report.SkippedErrors = append(report.SkippedErrors, SkippedEntryError{
			LogicalName: entry.LogicalName,
			Message:     msg,
		})
	}
	return report, nil
}

func parseReportFromStderr(stderrBytes []byte) *ExportReport {
	idx := bytes.IndexByte(stderrBytes, '{')
	if idx < 0 {
		return nil
	}
	var rep ExportReport
	if json.Unmarshal(stderrBytes[idx:], &rep) == nil {
		return &rep
	}
	return nil
}

func formatUnsupportedError(entries []ReportEntry, ignoreErrorsRequested bool) error {
	var parts []string
	limit := len(entries)
	if limit > 5 {
		limit = 5
	}
	for i := 0; i < limit; i++ {
		e := entries[i]
		if e.Message != "" {
			parts = append(parts, fmt.Sprintf("%s: %s", e.LogicalName, e.Message))
		} else {
			parts = append(parts, e.LogicalName)
		}
	}
	prefix := "неподдерживаемый формат конфигурации"
	if ignoreErrorsRequested {
		prefix = "неподдерживаемый формат конфигурации (режим --ignore-errors не пропускает неподдерживаемый формат)"
	}
	if len(entries) > limit {
		return fmt.Errorf("%s (%d записей, первые %d): %s", prefix, len(entries), limit, strings.Join(parts, "; "))
	}
	return fmt.Errorf("%s (%d): %s", prefix, len(entries), strings.Join(parts, "; "))
}

func formatEngineError(report *ExportReport, stderrBytes []byte, waitErr error) error {
	if report == nil && len(stderrBytes) > 0 {
		report = parseReportFromStderr(stderrBytes)
	}
	if report != nil {
		var details []string
		for _, e := range report.Export.Storage.Entries {
			if e.Disposition == "failed" && e.Message != "" {
				details = append(details, e.Message)
			}
		}
		for _, e := range report.Errors {
			if e.Message != "" {
				details = append(details, e.Message)
			}
		}
		if len(details) > 0 {
			return errors.New(strings.Join(details, "; "))
		}
	}
	if s := strings.TrimSpace(string(stderrBytes)); s != "" {
		return errors.New(s)
	}
	if waitErr != nil {
		return fmt.Errorf("ошибка обработки CF/CFE: %w", waitErr)
	}
	return errors.New("XML-кодек завершился без отчёта")
}

// RunCFCommand executes a non-streaming ibcmd-rs cf subcommand (bootstrap, verify).
func RunCFCommand(ctx context.Context, enginePath string, cfArgs ...string) (*ExportReport, error) {
	args := append([]string{"cf"}, cfArgs...)
	cmd := exec.CommandContext(ctx, enginePath, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	raw := stdout.Bytes()
	if len(raw) == 0 {
		raw = stderr.Bytes()
	}
	var rep ExportReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		if runErr != nil {
			return nil, formatEngineError(nil, stderr.Bytes(), runErr)
		}
		return nil, errors.New("XML-кодек завершился без отчёта")
	}
	if runErr != nil || !rep.OK {
		return nil, formatEngineError(&rep, stderr.Bytes(), runErr)
	}
	return &rep, nil
}

// Pack builds a CF/CFE container from a project directory using ibcmd-rs cf
// bootstrap + cf verify, then verifies roundtrip integrity in memory via
// StreamExport without writing temporary verification files to disk.
func Pack(ctx context.Context, enginePath, sourceDir, outputFile, dbPath string) error {
	return PackWithPlatform(ctx, enginePath, sourceDir, outputFile, dbPath, "")
}

// PackWithPlatform builds a CF/CFE container using an explicit platform version
// or auto-detected version from Configuration.xml when platform is empty.
func PackWithPlatform(ctx context.Context, enginePath, sourceDir, outputFile, dbPath, platform string) error {
	resolvedPlatform := ResolvePlatform(sourceDir, platform)
	// Build a lightweight filtered hardlink view so .git, .deleted, sync.db, etc.
	// never reach ibcmd-rs bootstrap, and reject symlinks/reparse points.
	tmpView, err := os.MkdirTemp(filepath.Dir(outputFile), ".bslunpack-pack-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpView)

	dbExcludes := make([]string, 0, 4)
	if dbPath != "" {
		for _, sfx := range []string{"", "-wal", "-shm", "-journal"} {
			dbExcludes = append(dbExcludes, dbPath+sfx)
		}
	}
	isExcludedDB := func(p string) bool {
		for _, ex := range dbExcludes {
			if strings.EqualFold(p, ex) {
				return true
			}
		}
		return false
	}

	sourceFiles := make(map[string]string) // rel slash path -> abs source path
	err = filepath.WalkDir(sourceDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p == sourceDir {
			return nil
		}
		name := d.Name()
		lower := strings.ToLower(name)
		parent := filepath.Dir(p)
		if (parent == sourceDir && (lower == ".git" || lower == ".deleted" || lower == "bsl-sync-data")) ||
			strings.HasPrefix(lower, ".bslunpack-tmp-") ||
			strings.HasPrefix(lower, ".bslunpack-pack-") ||
			isExcludedDB(p) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if projectindex.IsLink(info) {
			return errors.New("ссылка в проекте: " + p)
		}
		rel, err := filepath.Rel(sourceDir, p)
		if err != nil {
			return err
		}
		dest := filepath.Join(tmpView, rel)
		if info.IsDir() {
			return os.MkdirAll(dest, 0700)
		}
		if err := os.Link(p, dest); err != nil {
			if err := copyFile(p, dest); err != nil {
				return err
			}
		}
		sourceFiles[filepath.ToSlash(rel)] = p
		return nil
	})
	if err != nil {
		return err
	}

	if _, err := RunCFCommand(ctx, enginePath, "bootstrap", tmpView, outputFile, "--base-free", "--platform", resolvedPlatform, "--revision", "format15"); err != nil {
		return err
	}
	if _, err := RunCFCommand(ctx, enginePath, "verify", outputFile); err != nil {
		return err
	}

	// Stream-verify roundtrip integrity in memory (no temp directory on disk).
	return verifyRoundtripStreaming(ctx, enginePath, outputFile, sourceDir, sourceFiles, resolvedPlatform)
}

// BuildPatchCFArgs builds the `ibcmd-rs cf ...` arguments for partial bootstrap.
func BuildPatchCFArgs(sourceDir, outputFile, listFile, mergeSettingsFile, platform string) []string {
	args := []string{"bootstrap", "--partial", "--platform", platform, "--list-file", listFile}
	if mergeSettingsFile != "" {
		args = append(args, "--merge-settings", mergeSettingsFile)
	}
	return append(args, sourceDir, outputFile)
}

// Patch builds a partial CF/CFE patch and optional MergeSettings.xml using
// `ibcmd-rs cf bootstrap --partial`, then verifies the resulting container.
// It returns the resolved platform version used for compilation.
func Patch(ctx context.Context, enginePath, sourceDir, outputFile, listFile, mergeSettingsFile, platform string) (string, error) {
	resolvedPlatform := ResolvePlatform(sourceDir, platform)
	cfArgs := BuildPatchCFArgs(sourceDir, outputFile, listFile, mergeSettingsFile, resolvedPlatform)
	if _, err := RunCFCommand(ctx, enginePath, cfArgs...); err != nil {
		return resolvedPlatform, err
	}
	if _, err := RunCFCommand(ctx, enginePath, "verify", outputFile); err != nil {
		return resolvedPlatform, err
	}
	return resolvedPlatform, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	return err
}

func verifyRoundtripStreaming(ctx context.Context, enginePath, containerPath, sourceDir string, sourceFiles map[string]string, platform string) error {
	viewPath, versions, cleanup, err := AdaptContainer(ctx, containerPath)
	if err != nil {
		return err
	}
	defer cleanup()

	expected := make(map[string]string, len(sourceFiles))
	for k, v := range sourceFiles {
		if k != "ConfigDumpInfo.xml" {
			expected[k] = v
		}
	}

	var mu sync.Mutex
	seen := make(map[string]struct{}, len(expected))
	metaObjects := make(map[string]*MetaObjectInfo)
	var roundtripInventory []byte

	type checkItem struct {
		rel  string
		data []byte
	}
	workers := runtime.GOMAXPROCS(0)
	ch := make(chan checkItem, workers*4)
	var firstErr error
	var errMu sync.Mutex
	setErr := func(e error) {
		errMu.Lock()
		if firstErr == nil {
			firstErr = e
		}
		errMu.Unlock()
	}
	hasErr := func() bool {
		errMu.Lock()
		defer errMu.Unlock()
		return firstErr != nil
	}

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range ch {
				if hasErr() || ctx.Err() != nil {
					continue
				}
				fixed, err := FixDocumentFormXML(item.rel, item.data)
				if err != nil {
					setErr(err)
					continue
				}
				if len(versions) > 0 {
					if info, ok := ParseMetaDataObject(item.rel, fixed); ok {
						mu.Lock()
						metaObjects[item.rel] = info
						mu.Unlock()
					}
				}
				if item.rel == "ConfigDumpInfo.xml" {
					mu.Lock()
					roundtripInventory = fixed
					mu.Unlock()
					continue
				}
				srcPath, ok := expected[item.rel]
				if !ok {
					setErr(fmt.Errorf("состав после сборки различается: лишний %s", item.rel))
					continue
				}
				mu.Lock()
				seen[item.rel] = struct{}{}
				mu.Unlock()
				srcBytes, err := os.ReadFile(srcPath)
				if err != nil {
					setErr(err)
					continue
				}
				if sha256.Sum256(srcBytes) == sha256.Sum256(fixed) {
					continue
				}
				if strings.HasSuffix(strings.ToLower(item.rel), ".xml") && XMLCanonicalEqual(srcBytes, fixed) {
					continue
				}
				setErr(fmt.Errorf("обратная проверка выявила изменение %s", item.rel))
			}
		}()
	}

	report, streamErr := StreamExportWithOptions(ctx, enginePath, viewPath, StreamExportOptions{
		Platform: platform,
	}, func(rel string, data []byte) error {
		if hasErr() {
			return firstErr
		}
		ch <- checkItem{rel: rel, data: data}
		return nil
	})
	close(ch)
	wg.Wait()

	if firstErr != nil {
		return firstErr
	}
	if streamErr != nil {
		return streamErr
	}

	if len(seen) != len(expected) {
		var missing []string
		for k := range expected {
			if _, ok := seen[k]; !ok {
				missing = append(missing, k)
			}
		}
		sort.Strings(missing)
		if len(missing) > 8 {
			missing = missing[:8]
		}
		return errors.New("состав после сборки различается: " + strings.Join(missing, ", "))
	}

	// Verify ConfigDumpInfo.xml resource retention if present in source.
	if invSrcPath, ok := sourceFiles["ConfigDumpInfo.xml"]; ok {
		if len(versions) > 0 {
			invBytes, err := BuildExtensionConfigDumpInfo(report.Export.Storage.Entries, versions, metaObjects)
			if err != nil {
				return err
			}
			roundtripInventory = invBytes
		}
		if len(roundtripInventory) == 0 {
			return errors.New("при сборке пропал ConfigDumpInfo.xml")
		}
		srcInvBytes, err := os.ReadFile(invSrcPath)
		if err != nil {
			return err
		}
		srcRecs := parseDumpInfoRecords(srcInvBytes)
		newRecs := parseDumpInfoRecords(roundtripInventory)
		for key, label := range srcRecs {
			parent, _, hasDot := strings.Cut(key, ".")
			if hasDot {
				if _, parentOK := newRecs[parent]; parentOK {
					if _, keyOK := newRecs[key]; !keyOK {
						return errors.New("при сборке пропал ресурс объекта из ConfigDumpInfo.xml: " + label)
					}
				}
			}
		}
	}
	return nil
}

func parseDumpInfoRecords(data []byte) map[string]string {
	out := make(map[string]string)
	dec := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, utf8BOM)))
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "Metadata" {
			continue
		}
		var id, name string
		for _, a := range se.Attr {
			switch a.Name.Local {
			case "id":
				id = a.Value
			case "name":
				name = a.Value
			}
		}
		if id != "" {
			out[id] = name
		}
	}
	return out
}
