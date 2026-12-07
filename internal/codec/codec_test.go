package codec

import (
	"bytes"
	"encoding/hex"
	"os"
	"strings"
	"testing"
)

func TestBraceRoundTrip(t *testing.T) {
	src := `{1,2,"hello ""world"", {1,2}",{3,4}}`
	nodes, err := DecodeBrace([]byte("\xef\xbb\xbf" + src))
	if err != nil {
		t.Fatalf("DecodeBrace failed: %v", err)
	}
	got := string(EncodeBrace(nodes))
	if got != src {
		t.Fatalf("roundtrip mismatch:\ngot:  %s\nwant: %s", got, src)
	}
}

func TestFixDocumentFormXML(t *testing.T) {
	raw := "\xef\xbb\xbf<?xml version=\"1.0\" encoding=\"UTF-8\"?>\r\n" +
		"<Form xmlns=\"http://v8.1c.ru/8.3/xcf/logform\" xmlns:v8=\"http://v8.1c.ru/8.1/data/core\">\r\n" +
		"\t<AutoCommandBar name=\"ФормаКоманднаяПанель\" id=\"-1\"/>\r\n" +
		"\t<Attributes>\r\n" +
		"\t\t<Attribute name=\"Объект\" id=\"1\">\r\n" +
		"\t\t\t<Type><v8:Type>cfg:DocumentObject.Продажа</v8:Type></Type>\r\n" +
		"\t\t\t<MainAttribute>true</MainAttribute>\r\n" +
		"\t\t</Attribute>\r\n" +
		"\t</Attributes>\r\n" +
		"</Form>"

	fixed, err := FixDocumentFormXML("Documents/Продажа/Forms/ФормаДокумента/Ext/Form.xml", []byte(raw))
	if err != nil {
		t.Fatalf("FixDocumentFormXML failed: %v", err)
	}
	if !strings.Contains(string(fixed), "<AutoTime>CurrentOrLast</AutoTime>\r\n\t<UsePostingMode>Auto</UsePostingMode>\r\n\t<RepostOnWrite>true</RepostOnWrite>\r\n\t<AutoCommandBar ") {
		t.Fatalf("expected posting defaults before AutoCommandBar, got:\n%s", string(fixed))
	}

	// Non-Document form should pass through untouched.
	untouched, err := FixDocumentFormXML("Catalogs/Товары/Forms/ФормаЭлемента/Ext/Form.xml", []byte(raw))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(untouched, []byte(raw)) {
		t.Fatalf("expected non-document form to remain untouched")
	}
}

func TestBuildExtensionConfigDumpInfo(t *testing.T) {
	cfgXML := []byte("\xef\xbb\xbf<?xml version=\"1.0\" encoding=\"UTF-8\"?>\r\n" +
		"<MetaDataObject xmlns=\"http://v8.1c.ru/8.3/MDClasses\">\r\n" +
		"\t<Configuration uuid=\"11111111-1111-1111-1111-111111111111\">\r\n" +
		"\t\t<Properties><Name>МоеРасширение</Name></Properties>\r\n" +
		"\t\t<ChildObjects/>\r\n" +
		"\t</Configuration>\r\n" +
		"</MetaDataObject>")
	modXML := []byte("\xef\xbb\xbf<?xml version=\"1.0\" encoding=\"UTF-8\"?>\r\n" +
		"<MetaDataObject xmlns=\"http://v8.1c.ru/8.3/MDClasses\">\r\n" +
		"\t<CommonModule uuid=\"22222222-2222-2222-2222-222222222222\">\r\n" +
		"\t\t<Properties><Name>ОбщийМодуль1</Name></Properties>\r\n" +
		"\t</CommonModule>\r\n" +
		"</MetaDataObject>")

	info1, ok1 := ParseMetaDataObject("Configuration.xml", cfgXML)
	info2, ok2 := ParseMetaDataObject("CommonModules/ОбщийМодуль1.xml", modXML)
	if !ok1 || !ok2 {
		t.Fatalf("ParseMetaDataObject failed: ok1=%v ok2=%v", ok1, ok2)
	}
	v1, _ := hex.DecodeString("00112233445566778899aabbccddeeff00112233")
	v2, _ := hex.DecodeString("ffeeddccbbaa99887766554433221100ffeeddcc")
	v2mod, _ := hex.DecodeString("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")

	entries := []ReportEntry{
		{LogicalName: "11111111-1111-1111-1111-111111111111", Outputs: []string{"Configuration.xml"}},
		{LogicalName: "22222222-2222-2222-2222-222222222222", Outputs: []string{"CommonModules/ОбщийМодуль1.xml"}},
		{LogicalName: "22222222-2222-2222-2222-222222222222.0", Outputs: []string{"CommonModules/ОбщийМодуль1/Ext/Module.bsl"}},
	}
	versions := map[string][]byte{
		"11111111-1111-1111-1111-111111111111":   v1,
		"22222222-2222-2222-2222-222222222222":   v2,
		"22222222-2222-2222-2222-222222222222.0": v2mod,
	}
	objects := map[string]*MetaObjectInfo{
		"Configuration.xml":              info1,
		"CommonModules/ОбщийМодуль1.xml": info2,
	}

	out, err := BuildExtensionConfigDumpInfo(entries, versions, objects)
	if err != nil {
		t.Fatalf("BuildExtensionConfigDumpInfo failed: %v", err)
	}
	s := string(out)
	if !bytes.HasPrefix(out, utf8BOM) {
		t.Fatalf("expected UTF-8 BOM")
	}
	for _, want := range []string{
		`name="Configuration.МоеРасширение" id="11111111-1111-1111-1111-111111111111" configVersion="00112233445566778899aabbccddeeff00112233"/>`,
		`name="CommonModule.ОбщийМодуль1" id="22222222-2222-2222-2222-222222222222" configVersion="ffeeddccbbaa99887766554433221100ffeeddcc"/>`,
		`name="CommonModule.ОбщийМодуль1.Module" id="22222222-2222-2222-2222-222222222222.0" configVersion="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"/>`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing expected entry %q in:\n%s", want, s)
		}
	}
}

func TestBuildExtensionConfigDumpInfoChildCommandModule(t *testing.T) {
	catXML := []byte("\xef\xbb\xbf<?xml version=\"1.0\" encoding=\"UTF-8\"?>\r\n" +
		"<MetaDataObject xmlns=\"http://v8.1c.ru/8.3/MDClasses\">\r\n" +
		"\t<Catalog uuid=\"cab84b9c-3319-4b36-861c-ea11acf2fdee\">\r\n" +
		"\t\t<Properties><Name>ПунктыНазначения</Name></Properties>\r\n" +
		"\t\t<ChildObjects>\r\n" +
		"\t\t\t<Command uuid=\"bb41b2f1-2c84-4e2e-bfcd-52e940979614\">\r\n" +
		"\t\t\t\t<Properties><Name>Автостанции</Name></Properties>\r\n" +
		"\t\t\t</Command>\r\n" +
		"\t\t</ChildObjects>\r\n" +
		"\t</Catalog>\r\n" +
		"</MetaDataObject>")

	info, ok := ParseMetaDataObject("Catalogs/ПунктыНазначения.xml", catXML)
	if !ok {
		t.Fatalf("ParseMetaDataObject failed")
	}
	vCat, _ := hex.DecodeString("c16d89b60baf6ec1c59bd4daed526696b51a08ce")
	vCmd, _ := hex.DecodeString("38a9d5d0e37e2770b012d44788f166a96739da56")

	entries := []ReportEntry{
		{LogicalName: "cab84b9c-3319-4b36-861c-ea11acf2fdee", Outputs: []string{"Catalogs/ПунктыНазначения.xml"}},
		{LogicalName: "bb41b2f1-2c84-4e2e-bfcd-52e940979614.2", Outputs: []string{"Catalogs/ПунктыНазначения/Commands/Автостанции/Ext/CommandModule.bsl"}},
	}
	versions := map[string][]byte{
		"cab84b9c-3319-4b36-861c-ea11acf2fdee":   vCat,
		"bb41b2f1-2c84-4e2e-bfcd-52e940979614.2": vCmd,
	}
	objects := map[string]*MetaObjectInfo{
		"Catalogs/ПунктыНазначения.xml": info,
	}

	out, err := BuildExtensionConfigDumpInfo(entries, versions, objects)
	if err != nil {
		t.Fatalf("BuildExtensionConfigDumpInfo failed: %v", err)
	}
	s := string(out)
	for _, want := range []string{
		`<Metadata name="Catalog.ПунктыНазначения.Command.Автостанции" id="bb41b2f1-2c84-4e2e-bfcd-52e940979614"/>`,
		`<Metadata name="Catalog.ПунктыНазначения.Command.Автостанции.CommandModule" id="bb41b2f1-2c84-4e2e-bfcd-52e940979614.2" configVersion="38a9d5d0e37e2770b012d44788f166a96739da56"/>`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing expected entry %q in:\n%s", want, s)
		}
	}
}

func TestXMLCanonicalEqual(t *testing.T) {
	a := []byte(`<Root b="2" a="1"><Child></Child></Root>`)
	b := []byte("\xef\xbb\xbf" + `<Root a="1" b="2"><Child/></Root>`)
	if !XMLCanonicalEqual(a, b) {
		t.Fatalf("expected canonical XML equality")
	}
}

func TestAdaptTestBSL(t *testing.T) {
	p := `C:\dev.vibe\1Cbots\examples\TestBSL.cf`
	f, err := os.Open(p)
	if err != nil {
		t.Skip("TestBSL.cf not available")
	}
	defer f.Close()
	st, _ := f.Stat()
	m, err := LastMember(f, st.Size())
	if err != nil {
		t.Fatalf("LastMember: %v", err)
	}
	for name, e := range m.Entries {
		if !strings.HasSuffix(name, ".0") {
			continue
		}
		b := e.Blob
		pref, err := b.InflatePrefix(f, 20)
		if err != nil {
			continue
		}
		trimmed := bytes.TrimPrefix(pref, utf8BOM)
		if !bytes.HasPrefix(trimmed, []byte("{4,")) {
			continue
		}
		data, err := b.Inflate(f, maxForm)
		if err != nil {
			t.Fatalf("Inflate %s: %v", name, err)
		}
		match59 := form59Pattern.Match(data)
		_, changed, err := NormalizeForm851(data)
		t.Logf("%s: len=%d match59=%v changed=%v err=%v head=%q", name, len(data), match59, changed, err, string(trimmed[:min(len(trimmed), 20)]))
	}
}

func TestClassifyReportEntry(t *testing.T) {
	cases := []struct {
		name  string
		entry ReportEntry
		want  EntryClass
	}{
		{
			name:  "supported",
			entry: ReportEntry{LogicalName: "abc.0", Disposition: "supported"},
			want:  EntrySupported,
		},
		{
			name:  "root_control",
			entry: ReportEntry{LogicalName: "version", Disposition: "opaque"},
			want:  EntrySupported,
		},
		{
			name:  "corrupt_deflate_is_data_error",
			entry: ReportEntry{LogicalName: "67181ebd.0", Disposition: "failed", Message: "failed to inflate source asset QrLib: failed to inflate raw deflate blob: corrupt deflate stream"},
			want:  EntryDataError,
		},
		{
			name:  "flowchart_extract_error_is_data_error",
			entry: ReportEntry{LogicalName: "dad11c2e.7", Disposition: "failed", Message: "failed to extract business process flowchart from source asset BusinessProcesses\\Задание\\Ext\\Flowchart.xml"},
			want:  EntryDataError,
		},
		{
			name:  "unsupported_container_rev_is_format",
			entry: ReportEntry{LogicalName: "031ac280.0", Disposition: "failed", Message: "failed to parse form body: Form body declares unsupported container revision 2"},
			want:  EntryUnsupportedFormat,
		},
		{
			name:  "dcs_unsupported_is_format",
			entry: ReportEntry{LogicalName: "05f1f184.0", Disposition: "failed", Message: "[error dcs.template-normalize.primary-schema-parse unsupported] primary schema file matched no admitted parser"},
			want:  EntryUnsupportedFormat,
		},
		{
			name:  "opaque_legacy_is_format",
			entry: ReportEntry{LogicalName: "037842ca", Disposition: "opaque", Message: "Constants/X.xml not written (unknown, metadata_source.constant.unknown.legacy_option_none: legacy_option_none)"},
			want:  EntryUnsupportedFormat,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyReportEntry(tc.entry); got != tc.want {
				t.Fatalf("ClassifyReportEntry(%+v) = %v, want %v", tc.entry, got, tc.want)
			}
		})
	}
}
