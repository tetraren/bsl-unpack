package codec

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDetectPlatform(t *testing.T) {
	dir := t.TempDir()
	// Missing file -> default
	if got := DetectPlatform(dir); got != DefaultPlatform {
		t.Fatalf("missing Configuration.xml: got %q, want %q", got, DefaultPlatform)
	}

	// 2.20 -> 8.3.27
	xml220 := `<?xml version="1.0" encoding="UTF-8"?><MetaDataObject xmlns="http://v8.1c.ru/8.3/MDClasses" version="2.20"><Configuration uuid="11111111-1111-1111-1111-111111111111"/></MetaDataObject>`
	if err := os.WriteFile(filepath.Join(dir, "Configuration.xml"), []byte(xml220), 0600); err != nil {
		t.Fatal(err)
	}
	if got := DetectPlatform(dir); got != DefaultPlatform {
		t.Fatalf("version 2.20: got %q, want %q", got, DefaultPlatform)
	}

	// 2.21 -> 8.5.1
	xml221 := `<?xml version="1.0" encoding="UTF-8"?><MetaDataObject xmlns="http://v8.1c.ru/8.3/MDClasses" version="2.21"><Configuration uuid="11111111-1111-1111-1111-111111111111"/></MetaDataObject>`
	if err := os.WriteFile(filepath.Join(dir, "Configuration.xml"), []byte(xml221), 0600); err != nil {
		t.Fatal(err)
	}
	if got := DetectPlatform(dir); got != Platform851 {
		t.Fatalf("version 2.21: got %q, want %q", got, Platform851)
	}

	// Explicit override wins
	if got := ResolvePlatform(dir, "8.3.27"); got != "8.3.27" {
		t.Fatalf("override: got %q, want 8.3.27", got)
	}
}

func TestBuildPatchCFArgs(t *testing.T) {
	got := BuildPatchCFArgs(`C:\src`, `C:\out\delta.cf`, `C:\tmp\list.txt`, `C:\out\delta.merge.xml`, "8.3.27")
	want := []string{
		"bootstrap", "--partial",
		"--platform", "8.3.27",
		"--list-file", `C:\tmp\list.txt`,
		"--merge-settings", `C:\out\delta.merge.xml`,
		`C:\src`, `C:\out\delta.cf`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	gotNoMerge := BuildPatchCFArgs(`C:\src`, `C:\out\delta.cfe`, `C:\tmp\list.txt`, "", "8.5.1")
	wantNoMerge := []string{
		"bootstrap", "--partial",
		"--platform", "8.5.1",
		"--list-file", `C:\tmp\list.txt`,
		`C:\src`, `C:\out\delta.cfe`,
	}
	if !reflect.DeepEqual(gotNoMerge, wantNoMerge) {
		t.Fatalf("got %v, want %v", gotNoMerge, wantNoMerge)
	}
}
