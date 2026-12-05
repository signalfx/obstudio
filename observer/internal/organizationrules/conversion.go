package organizationrules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/net/html"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type boundedOutput struct {
	bytes.Buffer
	limit int
}

func (b *boundedOutput) Write(data []byte) (int, error) {
	if b.Len()+len(data) > b.limit {
		return 0, errors.New("agent output exceeds limit")
	}
	return b.Buffer.Write(data)
}

// bytes.Buffer's promoted ReadFrom would let io.Copy bypass Write's limit.
func (b *boundedOutput) ReadFrom(reader io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{b}, reader)
}

const maxDocumentDepth = 128

type SourceDocument struct {
	Name    string            `json:"name"`
	Format  string            `json:"format"`
	Content string            `json:"content"`
	Issues  []ConversionIssue `json:"issues"`
	URL     string            `json:"url,omitempty"`
	Version int               `json:"version,omitempty"`
}

type ConversionIssue struct {
	Kind   string `json:"kind"`
	Source string `json:"source"`
	Reason string `json:"reason"`
}

func documentContentIssues(source SourceDocument) ([]ConversionIssue, error) {
	issues := append([]ConversionIssue{}, source.Issues...)
	if len(source.Content) > MaxDocumentBytes || !utf8.ValidString(source.Content) {
		return issues, errors.New("document must be UTF-8 and at most 1 MiB")
	}
	if strings.EqualFold(source.Format, "html") {
		content, err := confluenceStorageHTML(source.Content)
		if err != nil {
			return issues, err
		}
		doc, err := html.Parse(strings.NewReader(content))
		if err != nil {
			return issues, err
		}
		var inspect func(*html.Node, int)
		inspect = func(node *html.Node, depth int) {
			if len(issues) >= 1000 {
				return
			}
			if depth > maxDocumentDepth {
				issues = append(issues, ConversionIssue{Kind: "unreadable", Source: source.Name, Reason: "nested document content exceeded the supported depth"})
				return
			}
			if node.Type == html.ElementNode {
				switch node.Data {
				case "img", "iframe", "object", "embed", "video", "audio", "svg", "canvas", "picture":
					issues = append(issues, ConversionIssue{Kind: "unreadable", Source: source.Name + " <" + node.Data + ">", Reason: "embedded media was not read; provide its requirements as text or through the configured document reader"})
				}
			}
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				inspect(child, depth+1)
			}
		}
		inspect(doc, 0)
	}
	if strings.EqualFold(source.Format, "adf") {
		var root any
		if err := json.Unmarshal([]byte(source.Content), &root); err != nil {
			return issues, err
		}
		var inspect func(any, int)
		inspect = func(value any, depth int) {
			if len(issues) >= 1000 {
				return
			}
			if depth > maxDocumentDepth {
				issues = append(issues, ConversionIssue{Kind: "unreadable", Source: source.Name, Reason: "nested document content exceeded the supported depth"})
				return
			}
			node, ok := value.(map[string]any)
			if !ok {
				return
			}
			kind, _ := node["type"].(string)
			switch kind {
			case "media", "mediaSingle", "mediaGroup", "mediaInline", "extension", "bodiedExtension", "inlineExtension":
				issues = append(issues, ConversionIssue{Kind: "unreadable", Source: source.Name + " " + kind, Reason: "embedded content or linked material was not read; provide its requirements as text or through the configured document reader"})
			}
			if children, ok := node["content"].([]any); ok {
				for _, child := range children {
					inspect(child, depth+1)
				}
			}
		}
		inspect(root, 0)
	}
	if source.Format == "" || strings.EqualFold(source.Format, "md") || strings.EqualFold(source.Format, "markdown") {
		for _, gap := range markdownConversionLayout(source.Content).gaps {
			issues = append(issues, ConversionIssue{Kind: "unreadable", Source: source.Name, Reason: gap.reason})
		}
	}
	return issues, nil
}

func sourceText(source SourceDocument) (string, error) {
	switch strings.ToLower(source.Format) {
	case "", "text", "txt", "md", "markdown":
		return source.Content, nil
	case "html":
		content, err := confluenceStorageHTML(source.Content)
		if err != nil {
			return "", err
		}
		doc, err := html.Parse(strings.NewReader(content))
		if err != nil {
			return "", err
		}
		out := &conversionTextBuilder{}
		orderedNumbers := map[*html.Node]int{}
		var walk func(*html.Node, int, int, bool, bool)
		walk = func(node *html.Node, depth, listDepth int, inItem, escape bool) {
			if depth > maxDocumentDepth {
				return
			}
			if node.Type == html.ElementNode && (node.Data == "script" || node.Data == "style" || node.Data == "iframe") {
				return
			}
			if confluenceFormattingNode(node, depth) {
				return
			}
			if reference := confluenceReference(node); reference != "" {
				out.WriteString(" [" + reference + "] ")
				return
			}
			if node.Type == html.ElementNode && node.Data == "table" {
				text := htmlConversionTable(node, depth, func(cell *html.Node, depth int, escape bool) string {
					parent := out
					out = &conversionTextBuilder{}
					for child := cell.FirstChild; child != nil; child = child.NextSibling {
						walk(child, depth+1, 0, false, escape)
					}
					text := out.String()
					out = parent
					return text
				})
				out.WriteString(text)
				return
			}
			if node.Type == html.ElementNode && node.Data == "ac:plain-text-body" {
				literal := htmlLiteralText(node, depth)
				fence := conversionLiteralFence(literal)
				if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
					out.WriteByte('\n')
				}
				out.WriteString(fence + "\n" + literal + "\n" + fence + "\n\n")
				return
			}
			if node.Type == html.ElementNode && node.Data == "pre" {
				literal := htmlLiteralText(node, depth)
				fence := conversionLiteralFence(literal)
				if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
					out.WriteByte('\n')
				}
				out.WriteString(fence + "\n" + literal + "\n" + fence + "\n\n")
				return
			}
			if node.Type == html.ElementNode && (node.Data == "td" || node.Data == "th") {
				out.WriteString(strings.Join(strings.Fields(htmlLiteralText(node, depth)), " ") + " | ")
				return
			}
			if node.Type == html.TextNode {
				text := strings.Join(strings.Fields(node.Data), " ")
				if text == "" {
					if node.Parent != nil {
						switch node.Parent.Data {
						case "p", "span", "strong", "em", "a", "b", "i", "li":
							out.WriteByte(' ')
						}
					}
					return
				}
				if strings.TrimLeft(node.Data, " \n\t\r") != node.Data {
					out.WriteByte(' ')
				}
				if escape {
					text = conversionEscapeFragment(text, out.atBlockStart())
				}
				out.WriteString(text)
				if strings.TrimRight(node.Data, " \n\t\r") != node.Data {
					out.WriteByte(' ')
				}
				return
			}
			if node.Type == html.ElementNode {
				switch node.Data {
				case "h1", "h2", "h3", "h4", "h5", "h6":
					out.WriteString("\n" + strings.Repeat("#", int(node.Data[1]-'0')) + " ")
				case "ul", "ol":
					listDepth++
					if node.Data == "ol" {
						start, err := strconv.Atoi(confluenceAttribute(node, "start"))
						if err != nil {
							start = 1
						}
						orderedNumbers[node] = start
					}
				case "li", "ac:task":
					if !strings.HasSuffix(out.String(), "\n") {
						out.WriteByte('\n')
					}
					marker := "- "
					if node.Data == "li" && node.Parent != nil && node.Parent.Data == "ol" {
						number := orderedNumbers[node.Parent]
						if value, err := strconv.Atoi(confluenceAttribute(node, "value")); err == nil {
							number = value
						}
						orderedNumbers[node.Parent] = number + 1
						marker = strconv.Itoa(number) + ". "
					}
					out.WriteString(strings.Repeat("  ", max(0, listDepth-1)) + marker)
					inItem = true
				case "s", "del", "strike":
					out.WriteString("~~")
				case "time":
					if value := confluenceAttribute(node, "datetime"); value != "" {
						out.WriteString(" " + value + " ")
					}
				case "tr":
					out.WriteString("| ")
				case "blockquote":
					out.WriteString("\n> ")
				}
			}
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				walk(child, depth+1, listDepth, inItem, escape)
			}
			if node.Type == html.ElementNode {
				switch node.Data {
				case "s", "del", "strike":
					out.WriteString("~~")
				case "ul", "ol":
					if listDepth == 1 {
						out.WriteByte('\n')
					}
				case "a":
					for _, attr := range node.Attr {
						if attr.Key == "href" && strings.TrimSpace(attr.Val) != "" {
							out.WriteString(" (" + attr.Val + ")")
						}
					}
				case "p", "div":
					if !inItem {
						out.WriteString("\n\n")
					} else {
						out.WriteByte('\n')
					}
				case "tr", "li", "br", "ac:task":
					out.WriteByte('\n')
				case "ac:parameter":
					if node.Parent != nil && node.Parent.Data == "ac:structured-macro" && confluenceMacroName(node) == "title" {
						out.WriteString(":\n")
					} else {
						out.WriteString("\n\n")
					}
				case "table":
					out.WriteByte('\n')
				case "ac:adf-content":
					out.WriteString("\n\n")
				case "ac:adf-node":
					switch confluenceAttribute(node, "type") {
					case "paragraph", "heading", "listItem", "decisionItem", "taskItem":
						out.WriteString("\n\n")
					}
				case "h1", "h2", "h3", "h4", "h5", "h6", "blockquote":
					out.WriteString("\n\n")
				}
			}
		}
		walk(doc, 0, 0, false, true)
		return out.String(), nil
	case "adf":
		var root struct {
			Type    string            `json:"type"`
			Text    string            `json:"text"`
			Content []json.RawMessage `json:"content"`
		}
		var walk func(json.RawMessage, int, int, bool, bool, bool) (string, error)
		walk = func(raw json.RawMessage, depth, listDepth int, inItem, lineStart, escape bool) (string, error) {
			if depth > maxDocumentDepth {
				return "", nil
			}
			var node struct {
				Type    string            `json:"type"`
				Text    string            `json:"text"`
				Content []json.RawMessage `json:"content"`
				Attrs   struct {
					Level     int    `json:"level"`
					Text      string `json:"text"`
					ShortName string `json:"shortName"`
					Timestamp string `json:"timestamp"`
					URL       string `json:"url"`
					Title     string `json:"title"`
					Order     *int   `json:"order"`
				} `json:"attrs"`
				Marks []struct {
					Type  string `json:"type"`
					Attrs struct {
						Href string `json:"href"`
					} `json:"attrs"`
				} `json:"marks"`
			}
			if err := json.Unmarshal(raw, &node); err != nil {
				return "", err
			}
			if node.Type == "table" {
				return adfConversionTable(node.Content, depth, func(raw json.RawMessage, depth, listDepth int, inItem, escape bool) (string, error) {
					return walk(raw, depth, listDepth, inItem, true, escape)
				})
			}
			if node.Type == "codeBlock" {
				var literal strings.Builder
				for _, child := range node.Content {
					var text struct {
						Type string `json:"type"`
						Text string `json:"text"`
					}
					if err := json.Unmarshal(child, &text); err != nil {
						return "", err
					}
					if text.Type != "text" {
						return "", errors.New("unsupported ADF code content")
					}
					literal.WriteString(text.Text)
				}
				fence := conversionLiteralFence(literal.String())
				return "\n" + fence + "\n" + literal.String() + "\n" + fence + "\n", nil
			}
			var out conversionTextBuilder
			if (node.Type == "expand" || node.Type == "nestedExpand") && node.Attrs.Title != "" {
				title := node.Attrs.Title
				if escape {
					title = conversionEscapeText(title)
				}
				out.WriteString(title + ":\n")
			}
			if node.Type == "heading" {
				level := node.Attrs.Level
				if level < 1 || level > 6 {
					level = 1
				}
				out.WriteString(strings.Repeat("#", level) + " ")
			}
			switch node.Type {
			case "bulletList", "orderedList", "taskList", "decisionList":
				listDepth++
				if inItem {
					out.WriteByte('\n')
				}
			case "listItem", "taskItem", "decisionItem":
				out.WriteString(strings.Repeat("  ", max(0, listDepth-1)) + "- ")
				inItem = true
			}
			if node.Type == "tableRow" {
				out.WriteString("| ")
			}
			switch node.Type {
			case "paragraph", "heading", "tableCell", "tableHeader", "listItem", "taskItem", "decisionItem":
				lineStart = true
			}
			text := node.Text
			if escape {
				text = conversionEscapeFragment(text, lineStart)
			}
			for _, mark := range node.Marks {
				if mark.Type == "strike" {
					text = "~~" + text + "~~"
				}
			}
			out.WriteString(text)
			for _, mark := range node.Marks {
				if mark.Type == "link" && mark.Attrs.Href != "" {
					out.WriteString(" (" + mark.Attrs.Href + ")")
				}
			}
			switch node.Type {
			case "mention", "status":
				out.WriteString(node.Attrs.Text)
			case "emoji":
				out.WriteString(node.Attrs.ShortName)
			case "date":
				out.WriteString(node.Attrs.Timestamp)
			case "inlineCard", "blockCard", "embedCard":
				out.WriteString(node.Attrs.URL)
			}
			for index, child := range node.Content {
				childLineStart := lineStart
				if out.Len() > 0 {
					childLineStart = out.atBlockStart()
				}
				s, err := walk(child, depth+1, listDepth, inItem, childLineStart, escape)
				if err != nil {
					return "", err
				}
				if node.Type == "orderedList" {
					start := 1
					if node.Attrs.Order != nil {
						start = *node.Attrs.Order
					}
					indent := strings.Repeat("  ", max(0, listDepth-1))
					s = strings.TrimPrefix(s, indent+"- ")
					s = indent + strconv.Itoa(start+index) + ". " + s
				}
				out.WriteString(s)
			}
			switch node.Type {
			case "tableCell", "tableHeader":
				return strings.Join(strings.Fields(out.String()), " ") + " | ", nil
			case "paragraph":
				if !inItem {
					out.WriteString("\n\n")
				} else {
					out.WriteByte('\n')
				}
			case "table":
				out.WriteByte('\n')
			case "heading":
				out.WriteString("\n\n")
			case "tableRow", "listItem", "taskItem", "decisionItem", "hardBreak":
				out.WriteByte('\n')
			case "blockquote":
				return "> " + strings.ReplaceAll(strings.TrimSpace(out.String()), "\n", "\n> ") + "\n\n", nil
			}
			return out.String(), nil
		}
		if err := json.Unmarshal([]byte(source.Content), &root); err != nil {
			return "", err
		}
		if root.Type != "doc" {
			return "", errors.New("expected an ADF doc")
		}
		return walk(json.RawMessage(source.Content), 0, 0, false, true, true)
	default:
		return "", fmt.Errorf("unsupported document format %q; upload text, Markdown, HTML or Confluence ADF", source.Format)
	}
}

func conversionLiteralFence(text string) string {
	return conversionBlockFence(text, '`')
}

func conversionBlockFence(text string, marker rune) string {
	maxRun, run := 2, 0
	for _, char := range text {
		if char == marker {
			run++
			if run > maxRun {
				maxRun = run
			}
		} else {
			run = 0
		}
	}
	return strings.Repeat(string(marker), maxRun+1)
}

// Escape only text that could become a block marker in the normalized Markdown.
func conversionEscapeText(text string) string {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed == "" {
			continue
		}
		prefix := line[:len(line)-len(trimmed)]
		if strings.ContainsRune("`~|#>=", rune(trimmed[0])) || strings.HasPrefix(trimmed, ":::") || strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "+ ") || strings.HasPrefix(trimmed, "* ") || strings.Trim(trimmed, "-*_") == "" {
			lines[index] = prefix + "\\" + trimmed
			continue
		}
		for position, char := range trimmed {
			if char >= '0' && char <= '9' {
				continue
			}
			if position > 0 && (char == '.' || char == ')') && strings.HasPrefix(trimmed[position+1:], " ") {
				lines[index] = prefix + trimmed[:position] + "\\" + trimmed[position:]
			}
			break
		}
	}
	return strings.Join(lines, "\n")
}

func htmlLiteralText(node *html.Node, depth int) string {
	if depth > maxDocumentDepth || confluenceFormattingNode(node, depth) || (node.Type == html.ElementNode && (node.Data == "script" || node.Data == "style" || node.Data == "iframe")) {
		return ""
	}
	if node.Type == html.TextNode {
		return node.Data
	}
	var text strings.Builder
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		text.WriteString(htmlLiteralText(child, depth+1))
	}
	if node.Type == html.ElementNode {
		if node.Data == "a" {
			for _, attribute := range node.Attr {
				if attribute.Key == "href" && attribute.Val != "" {
					text.WriteString(" (" + attribute.Val + ")")
				}
			}
		}
		switch node.Data {
		case "p", "li", "div", "br":
			text.WriteByte('\n')
		}
	}
	return text.String()
}

// Track only the current line's marker prefix. Re-scanning a growing line for
// every inline fragment makes otherwise bounded documents quadratic to render.
type conversionTextBuilder struct {
	text               strings.Builder
	marker             rune
	hashes             int
	spaced, asciiSpace bool
}

func (b *conversionTextBuilder) WriteString(value string) (int, error) {
	for _, char := range value {
		b.track(char)
	}
	return b.text.WriteString(value)
}

func (b *conversionTextBuilder) WriteByte(value byte) error {
	b.track(rune(value))
	return b.text.WriteByte(value)
}

func (b *conversionTextBuilder) Len() int       { return b.text.Len() }
func (b *conversionTextBuilder) String() string { return b.text.String() }

func (b *conversionTextBuilder) track(char rune) {
	if char == '\n' {
		b.marker, b.hashes, b.spaced, b.asciiSpace = 0, 0, false, false
		return
	}
	b.asciiSpace = char == ' ' || char == '\t'
	if unicode.IsSpace(char) {
		b.spaced = b.spaced || b.marker != 0
		return
	}
	if b.spaced {
		b.marker = '!'
		return
	}
	switch b.marker {
	case 0:
		switch {
		case char >= '0' && char <= '9':
			b.marker = '0'
		case char == '#':
			b.marker, b.hashes = '#', 1
		case char == '-' || char == '+' || char == '*' || char == '>':
			b.marker = char
		default:
			b.marker = '!'
		}
	case '0':
		if char == '.' || char == ')' {
			b.marker = '.'
		} else if char < '0' || char > '9' {
			b.marker = '!'
		}
	case '#':
		if char == '#' && b.hashes < 6 {
			b.hashes++
		} else {
			b.marker = '!'
		}
	default:
		b.marker = '!'
	}
}

func (b *conversionTextBuilder) atBlockStart() bool {
	return b.marker == 0 || b.marker != '!' && b.marker != '0' && b.spaced && b.asciiSpace
}

func conversionEscapeFragment(text string, lineStart bool) string {
	if lineStart {
		return conversionEscapeText(text)
	}
	if newline := strings.IndexByte(text, '\n'); newline >= 0 {
		return text[:newline+1] + conversionEscapeText(text[newline+1:])
	}
	return text
}
