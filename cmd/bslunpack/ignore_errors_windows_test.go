package main

import (
	"bsl-sync-client/projectindex"
	"bslunpack/internal/codec"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestIgnoreErrorsAndPackLockLifecycle(t *testing.T) {
	exe := filepath.Join("..", "..", "dist", "bslunpack.exe")
	if _, err := os.Stat(exe); err != nil {
		t.Skip("dist/bslunpack.exe not built:", err)
	}
	validCF := filepath.Join("..", "..", "..", "examples", "TestBSL.cf")
	if _, err := os.Stat(validCF); err != nil {
		t.Skip("examples/TestBSL.cf not found:", err)
	}

	tmp := t.TempDir()
	corruptCF := filepath.Join(tmp, "TestBSL_corrupt.cf")

	// Corrupt one binary asset (.0) deflate stream cleanly via Member.Rewrite.
	f, err := os.Open(validCF)
	if err != nil {
		t.Fatal(err)
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		t.Fatal(err)
	}
	member, err := codec.LastMember(f, st.Size())
	if err != nil {
		f.Close()
		t.Fatal(err)
	}
	const targetEntry = "ccd92ee0-c36f-4245-9553-2e7393891ef2.0"
	if _, ok := member.Entries[targetEntry]; !ok {
		f.Close()
		t.Fatalf("expected entry %s in TestBSL.cf", targetEntry)
	}
	corruptPayload := []byte{0xFF, 0xFE, 0xFD, 0xFC, 0x00, 0xAA, 0xBB, 0xCC, 0xDD, 0xEE}
	outF, err := os.Create(corruptCF)
	if err != nil {
		f.Close()
		t.Fatal(err)
	}
	err = member.Rewrite(f, outF, map[string][]byte{targetEntry: corruptPayload})
	outF.Close()
	f.Close()
	if err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(tmp, "sync.db")
	projDir := filepath.Join(tmp, "proj")
	outCF := filepath.Join(tmp, "out.cf")

	runCLI := func(args ...string) (int, string, string) {
		cmd := exec.Command(exe, args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				t.Fatalf("exec failed: %v", err)
			}
		}
		return code, stdout.String(), stderr.String()
	}

	// 1. Strict unpack must fail (exit 3) and suggest --ignore-errors.
	code, _, stderr := runCLI("unpack", corruptCF, projDir, "--db", dbPath, "--json-progress")
	if code != 3 {
		t.Fatalf("strict unpack exit = %d, want 3; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr, "--ignore-errors") {
		t.Fatalf("strict unpack stderr missing --ignore-errors hint: %s", stderr)
	}

	// 2. Unpack with --ignore-errors must succeed and record skipped_errors=1 and error_details.
	code, stdout, stderr := runCLI("unpack", corruptCF, projDir, "--ignore-errors", "--db", dbPath, "--json-progress")
	if code != 0 {
		t.Fatalf("--ignore-errors unpack exit = %d, want 0; stderr=%s", code, stderr)
	}
	var gotSkipped int
	var gotDetails []string
	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		var ev struct {
			Event         string   `json:"event"`
			SkippedErrors int      `json:"skipped_errors"`
			ErrorDetails  []string `json:"error_details"`
		}
		if json.Unmarshal([]byte(line), &ev) == nil && ev.Event == "result" {
			gotSkipped = ev.SkippedErrors
			gotDetails = ev.ErrorDetails
		}
	}
	if gotSkipped != 1 {
		t.Fatalf("result skipped_errors = %d, want 1; stdout=%s", gotSkipped, stdout)
	}
	if len(gotDetails) != 1 || !strings.Contains(gotDetails[0], "corrupt deflate") {
		t.Fatalf("result error_details = %v, want 1 corrupt deflate detail", gotDetails)
	}

	// 2b. Standalone console unpack with --ignore-errors must print each skipped error to diagnostics.
	code, _, stderr = runCLI("unpack", corruptCF, projDir, "--ignore-errors", "--db", dbPath)
	if code != 0 {
		t.Fatalf("standalone --ignore-errors unpack exit = %d, want 0; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr, "Ошибка при распаковке:") || !strings.Contains(stderr, "Файл пропущен.") {
		t.Fatalf("standalone console output missing skipped error notice: %s", stderr)
	}

	// Verify DB holds partial_errors=1.
	db, err := projectindex.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var partial int
	if err := db.QueryRow("SELECT partial_errors FROM unpack_project LIMIT 1").Scan(&partial); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	if partial != 1 {
		t.Fatalf("DB partial_errors = %d, want 1", partial)
	}

	// 3. Pack must NOT be blocked while partial_errors > 0, but MUST emit a warning.
	code, _, stderr = runCLI("pack", projDir, outCF, "--db", dbPath)
	if code == 4 {
		t.Fatalf("pack should warn, not block (got exit 4): stderr=%s", stderr)
	}
	if !strings.Contains(stderr, "часть метаданных может отсутствовать") {
		t.Fatalf("pack on partial project missing warning: stderr=%s", stderr)
	}

	// 4. Clean unpack of valid TestBSL.cf must succeed and clear partial_errors=0.
	code, stdout, stderr = runCLI("unpack", validCF, projDir, "--db", dbPath, "--json-progress")
	if code != 0 {
		t.Fatalf("clean unpack exit = %d, want 0; stderr=%s", code, stderr)
	}
	db, err = projectindex.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT partial_errors FROM unpack_project LIMIT 1").Scan(&partial); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	if partial != 0 {
		t.Fatalf("DB partial_errors after clean unpack = %d, want 0", partial)
	}

	// 5. Pack after clean unpack must NOT emit partial-unpack warning.
	code, _, stderr = runCLI("pack", projDir, outCF, "--db", dbPath)
	if strings.Contains(stderr, "распакован не полностью") {
		t.Fatalf("pack still warned after clean unpack: stderr=%s", stderr)
	}
	if code != 0 && !strings.Contains(stderr, "permission denied") {
		t.Fatalf("unexpected pack error after unlock: exit=%d stderr=%s", code, stderr)
	}
}
