package codec

import (
	"bytes"
	"errors"
	"strings"
)

const form851ItemClass = "02023637-7868-4a5f-8576-835a76e0c9ba"

var form851RootPanels = map[string]string{
	"-2": "ФормаВерхняяКоманднаяПанель",
	"-3": "ФормаНижняяКоманднаяПанель",
	"-4": "ФормаFABCommandBar",
}

// BraceNode is either a string token or a nested []BraceNode list.
type BraceNode = any

// DecodeBrace parses a 1C brace-delimited structure, preserving quoted strings
// (including doubled "" quotes, braces, and commas inside literals).
func DecodeBrace(data []byte) ([]BraceNode, error) {
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	src := string(data)
	root := make([]BraceNode, 0, 8)
	stack := [][]BraceNode{root}
	n := len(src)
	i := 0
	for i < n {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ',' {
			i++
			continue
		}
		if c == '{' {
			child := make([]BraceNode, 0, 8)
			stack = append(stack, child)
			i++
			continue
		}
		if c == '}' {
			if len(stack) == 1 {
				return nil, errors.New("лишняя скобка в данных формы")
			}
			completed := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			stack[len(stack)-1] = append(stack[len(stack)-1], completed)
			i++
			continue
		}
		if c == '"' {
			start := i
			i++
			closed := false
			for i < n {
				if src[i] == '"' {
					if i+1 < n && src[i+1] == '"' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, errors.New("повреждена строка в данных формы")
			}
			stack[len(stack)-1] = append(stack[len(stack)-1], src[start:i])
			continue
		}
		start := i
		for i < n {
			ch := src[i]
			if ch == '{' || ch == '}' || ch == ',' || ch == '"' || ch == ' ' {
				break
			}
			i++
		}
		tok := strings.TrimSpace(src[start:i])
		if tok != "" {
			stack[len(stack)-1] = append(stack[len(stack)-1], tok)
		}
	}
	if len(stack) != 1 {
		return nil, errors.New("неполная форма")
	}
	return stack[0], nil
}

// EncodeBrace serializes brace nodes back to compact 1C brace format.
func EncodeBrace(nodes []BraceNode) []byte {
	var b bytes.Buffer
	b.Grow(4096)
	var writeList func(list []BraceNode)
	writeList = func(list []BraceNode) {
		b.WriteByte('{')
		for idx, item := range list {
			if idx > 0 {
				b.WriteByte(',')
			}
			switch v := item.(type) {
			case string:
				b.WriteString(v)
			case []BraceNode:
				writeList(v)
			}
		}
		b.WriteByte('}')
	}
	for idx, root := range nodes {
		if idx > 0 {
			b.WriteByte('\n')
		}
		switch v := root.(type) {
		case string:
			b.WriteString(v)
		case []BraceNode:
			writeList(v)
		}
	}
	return b.Bytes()
}

func braceEqual(a, b BraceNode) bool {
	switch av := a.(type) {
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case []BraceNode:
		bv, ok := b.([]BraceNode)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if !braceEqual(av[i], bv[i]) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

var (
	panelExtraPrefix = []BraceNode{"1", "0", "1", []BraceNode{"0", []BraceNode{"0", []BraceNode{`"B"`, "1"}, "0"}}}
	panelTailBase    = []BraceNode{
		[]BraceNode{"1", "0"}, []BraceNode{"1", "0"}, "0", "1", "0", "0", "0", "2", "2",
		[]BraceNode{"4", "4", []BraceNode{"0"}, "4"},
		[]BraceNode{"8", "3", "0", "1", "100"},
		[]BraceNode{"0", "0", "0"}, "1",
	}
	panelTailEnd = []BraceNode{"0", "1", "0", "0", "0", "3", "3", "0"}
	panelBag10   = []BraceNode{"0", "1", "0", "1"}
	panelBag9    = []BraceNode{"1", "0", "1", "0"}
)

func isDefaultPanel(n BraceNode, kind string) bool {
	node, ok := n.([]BraceNode)
	if !ok {
		return false
	}
	if len(node) == 30 && braceEqual(node[2:6], panelExtraPrefix) {
		collapsed := make([]BraceNode, 0, 29)
		collapsed = append(collapsed, node[:4]...)
		collapsed = append(collapsed, "0")
		collapsed = append(collapsed, node[6:]...)
		node = collapsed
	}
	if len(node) != 29 {
		return false
	}
	if s, ok := node[0].(string); !ok || s != "22" {
		return false
	}
	idList, ok := node[1].([]BraceNode)
	if !ok || len(idList) != 2 {
		return false
	}
	if s, ok := idList[1].(string); !ok || s != form851ItemClass {
		return false
	}
	if !braceEqual(node[2:6], []BraceNode{"1", "0", "0", kind}) {
		return false
	}
	if _, ok := node[6].(string); !ok {
		return false
	}
	if !braceEqual(node[7:20], panelTailBase) {
		return false
	}
	bag := panelBag9
	if kind == "10" {
		bag = panelBag10
	}
	if !braceEqual(node[20], bag) {
		return false
	}
	return braceEqual(node[21:], panelTailEnd)
}

var rev59Marker = []BraceNode{"59", "0"}

// NormalizeForm851 translates generated 8.5.1 form panels into the layout
// understood by ibcmd-rs. Returns (encoded, true, nil) if modified.
func NormalizeForm851(data []byte) ([]byte, bool, error) {
	nodes, err := DecodeBrace(data)
	if err != nil {
		return nil, false, err
	}
	changed := false
	var visit func(n *BraceNode) error
	visit = func(n *BraceNode) error {
		node, ok := (*n).([]BraceNode)
		if !ok || len(node) == 0 {
			return nil
		}
		if tag, ok := node[0].(string); ok {
			if tag == "48" && len(node) > 15 {
				panelIdx := len(node) - 11
				if isDefaultPanel(node[panelIdx], "10") {
					panel := node[panelIdx].([]BraceNode)
					nameIdx := 6
					if len(panel) == 30 {
						nameIdx = 7
					}
					if name, ok := panel[nameIdx].(string); ok {
						limit := 11
						if len(node) < limit {
							limit = len(node)
						}
						for _, item := range node[:limit] {
							if s, ok := item.(string); ok && strings.HasSuffix(s, `"`) {
								if name == s[:len(s)-1]+`ПанельДействийВыделенныхСтрок"` {
									panel[1] = []BraceNode{"0"}
									changed = true
									break
								}
							}
						}
					}
				}
			}
			if tag == "59" {
				start := len(node) - 18
				if start < 0 {
					start = 0
				}
				rev := -1
				for i := start; i < len(node); i++ {
					if braceEqual(node[i], rev59Marker) {
						rev = i
						break
					}
				}
				if rev >= 0 && rev+2 <= len(node) {
					tail := append([]BraceNode(nil), node[rev+2:]...)
					for j := len(tail) - 1; j >= 1; j-- {
						bar := tail[j]
						if isDefaultPanel(bar, "9") {
							barList := bar.([]BraceNode)
							idList := barList[1].([]BraceNode)
							idKey, _ := idList[0].(string)
							nameStr, _ := barList[6].(string)
							prevFlag, _ := tail[j-1].(string)
							if form851RootPanels[idKey] == strings.Trim(nameStr, `"`) && prevFlag == "1" {
								tail = append(append(tail[:j-1], "0"), tail[j+1:]...)
								changed = true
							}
						}
					}
					if len(tail) != 12 {
						return errors.New("неподдерживаемый вариант панелей формы 8.5")
					}
					node = append(node[:rev+2], tail...)
					*n = node
				}
			}
		}
		for i := range node {
			if err := visit(&node[i]); err != nil {
				return err
			}
		}
		return nil
	}
	for i := range nodes {
		if err := visit(&nodes[i]); err != nil {
			return nil, false, err
		}
	}
	if !changed {
		return nil, false, nil
	}
	return EncodeBrace(nodes), true, nil
}
