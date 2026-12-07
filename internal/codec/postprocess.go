package codec

import (
	"bytes"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
)

const (
	nsMD = "http://v8.1c.ru/8.3/MDClasses"
	nsLF = "http://v8.1c.ru/8.3/xcf/logform"
	nsV8 = "http://v8.1c.ru/8.1/data/core"
)

var utf8BOM = []byte{0xef, 0xbb, 0xbf}

// FixDocumentFormXML injects implicit posting defaults into Document Form.xml
// when ibcmd-rs omits them, matching the native 1C platform XML writer.
func FixDocumentFormXML(relPath string, body []byte) ([]byte, error) {
	if !strings.HasPrefix(relPath, "Documents/") || path.Base(relPath) != "Form.xml" {
		return body, nil
	}
	dec := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(body, utf8BOM)))
	type attrType struct {
		Types []string `xml:"http://v8.1c.ru/8.1/data/core Type"`
	}
	type formAttr struct {
		Main string   `xml:"http://v8.1c.ru/8.3/xcf/logform MainAttribute"`
		Type attrType `xml:"http://v8.1c.ru/8.3/xcf/logform Type"`
	}
	var form struct {
		AutoTime       *string    `xml:"http://v8.1c.ru/8.3/xcf/logform AutoTime"`
		UsePostingMode *string    `xml:"http://v8.1c.ru/8.3/xcf/logform UsePostingMode"`
		RepostOnWrite  *string    `xml:"http://v8.1c.ru/8.3/xcf/logform RepostOnWrite"`
		Attributes     []formAttr `xml:"http://v8.1c.ru/8.3/xcf/logform Attributes>Attribute"`
	}
	if err := dec.Decode(&form); err != nil {
		return nil, fmt.Errorf("ошибка разбора %s: %w", relPath, err)
	}
	isDocObj := false
	for _, a := range form.Attributes {
		if strings.TrimSpace(a.Main) == "true" {
			for _, t := range a.Type.Types {
				if strings.HasPrefix(strings.TrimSpace(t), "cfg:DocumentObject.") {
					isDocObj = true
					break
				}
			}
			break
		}
	}
	if !isDocObj {
		return body, nil
	}
	if form.AutoTime != nil || form.UsePostingMode != nil || form.RepostOnWrite != nil {
		return body, nil
	}
	marker := []byte("\r\n\t<AutoCommandBar ")
	at := bytes.Index(body, marker)
	if at < 0 {
		return nil, fmt.Errorf("неподдерживаемое расположение командной панели %s", relPath)
	}
	defaults := []byte("\r\n\t<AutoTime>CurrentOrLast</AutoTime>\r\n\t<UsePostingMode>Auto</UsePostingMode>\r\n\t<RepostOnWrite>true</RepostOnWrite>")
	out := make([]byte, 0, len(body)+len(defaults))
	out = append(out, body[:at]...)
	out = append(out, defaults...)
	out = append(out, body[at:]...)
	return out, nil
}

// MetaChild is a child metadata object inside ChildObjects.
type MetaChild struct {
	Kind     string
	UUID     string
	Name     string
	Children []MetaChild
}

// MetaObjectInfo is a compact in-memory summary of an exported MetaDataObject XML.
type MetaObjectInfo struct {
	RelPath  string
	Kind     string
	UUID     string
	Name     string
	Children []MetaChild
}

// ParseMetaDataObject extracts lightweight metadata identity/children from an
// exported .xml file for CFE ConfigDumpInfo.xml reconstruction.
func ParseMetaDataObject(relPath string, data []byte) (*MetaObjectInfo, bool) {
	if !strings.HasSuffix(strings.ToLower(relPath), ".xml") {
		return nil, false
	}
	dec := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, utf8BOM)))
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if se.Name.Space != nsMD || se.Name.Local != "MetaDataObject" {
			return nil, false
		}
		// Find first child element (the metadata object itself).
		for {
			t2, err := dec.Token()
			if err != nil {
				return nil, false
			}
			switch el := t2.(type) {
			case xml.StartElement:
				obj := parseMetaElement(dec, el)
				return &MetaObjectInfo{
					RelPath:  relPath,
					Kind:     obj.Kind,
					UUID:     obj.UUID,
					Name:     obj.Name,
					Children: obj.Children,
				}, true
			case xml.EndElement:
				return nil, false
			}
		}
	}
}

func parseMetaElement(dec *xml.Decoder, start xml.StartElement) MetaChild {
	node := MetaChild{Kind: start.Name.Local}
	for _, attr := range start.Attr {
		if attr.Name.Local == "uuid" {
			node.UUID = attr.Value
			break
		}
	}
	depth := 1
	inProps := false
	inChildObjects := false
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 1 && t.Name.Space == nsMD && t.Name.Local == "Properties" {
				inProps = true
				depth++
				continue
			}
			if depth == 1 && t.Name.Space == nsMD && t.Name.Local == "ChildObjects" {
				inChildObjects = true
				depth++
				continue
			}
			if inProps && depth == 2 && t.Name.Space == nsMD && t.Name.Local == "Name" {
				var name string
				if err := dec.DecodeElement(&name, &t); err == nil {
					node.Name = name
				}
				continue
			}
			if inChildObjects && depth == 2 {
				hasUUID := false
				for _, attr := range t.Attr {
					if attr.Name.Local == "uuid" {
						hasUUID = true
						break
					}
				}
				if hasUUID {
					child := parseMetaElement(dec, t)
					node.Children = append(node.Children, child)
					continue
				}
			}
			depth++
		case xml.EndElement:
			depth--
			if depth == 1 {
				inProps = false
				inChildObjects = false
			}
		}
	}
	return node
}

// BuildExtensionConfigDumpInfo reconstructs ConfigDumpInfo.xml for a CFE
// extension purely in memory from the container's configinfo SHA-1 digests and
// the streamed MetaObjectInfo summaries.
func BuildExtensionConfigDumpInfo(entries []ReportEntry, versions map[string][]byte, objects map[string]*MetaObjectInfo) ([]byte, error) {
	type namedObj struct {
		label string
		obj   *MetaObjectInfo
	}
	// Sort objects by path depth (matching Python: sorted by len(parts)).
	objList := make([]*MetaObjectInfo, 0, len(objects))
	for _, o := range objects {
		objList = append(objList, o)
	}
	sort.Slice(objList, func(i, j int) bool {
		di := strings.Count(objList[i].RelPath, "/")
		dj := strings.Count(objList[j].RelPath, "/")
		if di != dj {
			return di < dj
		}
		return objList[i].RelPath < objList[j].RelPath
	})

	names := make(map[string]namedObj, len(objList)+len(entries))
	parentLabels := make(map[string]string, len(objList)*2)
	var indexChildren func(children []MetaChild, parentLabel string)
	indexChildren = func(children []MetaChild, parentLabel string) {
		for _, ch := range children {
			rel := parentLabel + "." + ch.Kind + "." + ch.Name
			if ch.UUID != "" {
				parentLabels[strings.ToLower(ch.UUID)] = rel
			}
			if len(ch.Children) > 0 {
				indexChildren(ch.Children, rel)
			}
		}
	}
	for _, obj := range objList {
		key := strings.ToLower(obj.UUID)
		var owner *MetaObjectInfo
		ownerDepth := -1
		for _, cand := range objList {
			if cand == obj {
				continue
			}
			prefix := strings.TrimSuffix(cand.RelPath, path.Ext(cand.RelPath)) + "/"
			if strings.HasPrefix(obj.RelPath, prefix) {
				d := strings.Count(cand.RelPath, "/")
				if d > ownerDepth {
					ownerDepth = d
					owner = cand
				}
			}
		}
		label := obj.Kind + "." + obj.Name
		if owner != nil {
			label = names[strings.ToLower(owner.UUID)].label + "." + label
		}
		names[key] = namedObj{label: label, obj: obj}
		parentLabels[key] = label
		if len(obj.Children) > 0 {
			indexChildren(obj.Children, label)
		}
	}

	for _, row := range entries {
		key := strings.ToLower(row.LogicalName)
		if _, ok := names[key]; ok {
			continue
		}
		if _, ok := versions[key]; !ok {
			continue
		}
		parent := key
		if dot := strings.IndexByte(key, '.'); dot >= 0 {
			parent = key[:dot]
		}
		parentLabel, ok := parentLabels[parent]
		if !ok || len(row.Outputs) == 0 {
			return nil, fmt.Errorf("неизвестная запись расширения: %s", key)
		}
		best := row.Outputs[0]
		bestDepth := strings.Count(best, "/")
		for _, out := range row.Outputs[1:] {
			if d := strings.Count(out, "/"); d < bestDepth {
				best = out
				bestDepth = d
			}
		}
		base := path.Base(best)
		stem := strings.TrimSuffix(base, path.Ext(base))
		names[key] = namedObj{label: parentLabel + "." + stem, obj: nil}
	}

	type kv struct {
		key   string
		label string
		obj   *MetaObjectInfo
	}
	sorted := make([]kv, 0, len(names))
	for k, v := range names {
		sorted = append(sorted, kv{key: k, label: v.label, obj: v.obj})
	}
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].label < sorted[j].label
	})

	var buf bytes.Buffer
	buf.Grow(len(sorted) * 128)
	buf.Write(utf8BOM)
	buf.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\r\n")
	buf.WriteString("<ConfigDumpInfo xmlns=\"http://v8.1c.ru/8.3/xcf/dumpinfo\" xmlns:xen=\"http://v8.1c.ru/8.3/xcf/enums\" xmlns:xs=\"http://www.w3.org/2001/XMLSchema\" xmlns:xsi=\"http://www.w3.org/2001/XMLSchema-instance\" format=\"Hierarchical\" version=\"2.21\">\r\n")
	buf.WriteString("\t<ConfigVersions>\r\n")

	var writeChildren func(children []MetaChild, parentLabel string, indent int)
	writeChildren = func(children []MetaChild, parentLabel string, indent int) {
		tabs := strings.Repeat("\t", indent)
		for _, ch := range children {
			rel := parentLabel + "." + ch.Kind + "." + ch.Name
			buf.WriteString(tabs)
			buf.WriteString("<Metadata name=\"")
			xmlEscapeAttr(&buf, rel)
			buf.WriteString("\" id=\"")
			xmlEscapeAttr(&buf, ch.UUID)
			if len(ch.Children) == 0 {
				buf.WriteString("\"/>\r\n")
			} else {
				buf.WriteString("\">\r\n")
				writeChildren(ch.Children, rel, indent+1)
				buf.WriteString(tabs)
				buf.WriteString("</Metadata>\r\n")
			}
		}
	}

	for _, item := range sorted {
		verHex := hex.EncodeToString(versions[item.key])
		buf.WriteString("\t\t<Metadata name=\"")
		xmlEscapeAttr(&buf, item.label)
		buf.WriteString("\" id=\"")
		xmlEscapeAttr(&buf, item.key)
		buf.WriteString("\" configVersion=\"")
		buf.WriteString(verHex)
		if item.obj == nil || len(item.obj.Children) == 0 {
			buf.WriteString("\"/>\r\n")
		} else {
			buf.WriteString("\">\r\n")
			writeChildren(item.obj.Children, item.label, 3)
			buf.WriteString("\t\t</Metadata>\r\n")
		}
	}
	buf.WriteString("\t</ConfigVersions>\r\n")
	buf.WriteString("</ConfigDumpInfo>")
	return buf.Bytes(), nil
}

func xmlEscapeAttr(buf *bytes.Buffer, s string) {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			buf.WriteString("&amp;")
		case '<':
			buf.WriteString("&lt;")
		case '>':
			buf.WriteString("&gt;")
		case '"':
			buf.WriteString("&quot;")
		default:
			buf.WriteByte(s[i])
		}
	}
}

// XMLCanonicalEqual checks whether two XML documents represent the same XML
// infoset (ignoring attribute order, self-closing vs empty-tag syntax, and
// namespace prefix differences).
func XMLCanonicalEqual(a, b []byte) bool {
	na, okA := normalizeXMLTokens(a)
	nb, okB := normalizeXMLTokens(b)
	return okA && okB && bytes.Equal(na, nb)
}

func normalizeXMLTokens(raw []byte) ([]byte, bool) {
	dec := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(raw, utf8BOM)))
	var out bytes.Buffer
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return out.Bytes(), true
		}
		if err != nil {
			return nil, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			out.WriteByte('<')
			out.WriteString(t.Name.Space)
			out.WriteByte('|')
			out.WriteString(t.Name.Local)
			attrs := make([]xml.Attr, 0, len(t.Attr))
			for _, a := range t.Attr {
				if a.Name.Space == "xmlns" || (a.Name.Space == "" && a.Name.Local == "xmlns") {
					continue
				}
				attrs = append(attrs, a)
			}
			sort.Slice(attrs, func(i, j int) bool {
				if attrs[i].Name.Space != attrs[j].Name.Space {
					return attrs[i].Name.Space < attrs[j].Name.Space
				}
				return attrs[i].Name.Local < attrs[j].Name.Local
			})
			for _, a := range attrs {
				out.WriteByte(' ')
				out.WriteString(a.Name.Space)
				out.WriteByte('|')
				out.WriteString(a.Name.Local)
				out.WriteByte('=')
				out.WriteString(a.Value)
			}
			out.WriteByte('>')
		case xml.EndElement:
			out.WriteString("</")
			out.WriteString(t.Name.Space)
			out.WriteByte('|')
			out.WriteString(t.Name.Local)
			out.WriteByte('>')
		case xml.CharData:
			out.WriteByte('T')
			out.Write(t)
			out.WriteByte(0)
		}
	}
}
