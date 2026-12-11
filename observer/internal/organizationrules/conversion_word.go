package organizationrules

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

const maxWordXMLBytes = 4 * MaxDocumentBytes

type wordElement struct {
	xml.StartElement
	children []*wordElement
	text     strings.Builder
}

func (element *wordElement) child(name string) *wordElement {
	if element != nil {
		for _, child := range element.children {
			if child.Name.Local == name && child.Name.Space == element.Name.Space {
				return child
			}
		}
	}
	return nil
}

func (element *wordElement) attribute(name string) string {
	if element != nil {
		for _, attr := range element.Attr {
			if attr.Name.Local == name {
				return attr.Value
			}
		}
	}
	return ""
}

func readWordXML(ctx context.Context, file *zip.File) (*wordElement, error) {
	if file.UncompressedSize64 > maxWordXMLBytes {
		return nil, errors.New("Word document content exceeds the supported size")
	}
	stream, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	reader := &io.LimitedReader{R: stream, N: maxWordXMLBytes + 1}
	decoder := xml.NewDecoder(reader)
	var root *wordElement
	var stack []*wordElement
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		token, err := decoder.Token()
		if err == io.EOF && root != nil && len(stack) == 0 && reader.N > 0 {
			return root, nil
		}
		if err != nil {
			return nil, errors.New("Word document contains unreadable XML")
		}
		switch node := token.(type) {
		case xml.Directive:
			return nil, errors.New("Word document contains unsupported XML directives")
		case xml.StartElement:
			if len(stack) >= maxDocumentDepth || (len(stack) == 0 && root != nil) {
				return nil, errors.New("Word document contains unsupported XML structure")
			}
			element := &wordElement{StartElement: node}
			if len(stack) == 0 {
				root = element
			} else {
				parent := stack[len(stack)-1]
				parent.children = append(parent.children, element)
			}
			stack = append(stack, element)
		case xml.CharData:
			if len(stack) > 0 && stack[len(stack)-1].Name.Local == "t" {
				element := stack[len(stack)-1]
				element.text.Write(node)
			}
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		}
	}
}

func readWordDocument(ctx context.Context, data []byte) (string, []ConversionIssue, error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(archive.File) > 2048 {
		return "", nil, errors.New("cannot read this Word file; choose a valid .docx document")
	}
	parts := make(map[string]*wordElement)
	for _, entry := range archive.File {
		switch entry.Name {
		case "word/document.xml", "word/_rels/document.xml.rels", "word/styles.xml", "word/numbering.xml":
			if parts[entry.Name] != nil {
				return "", nil, errors.New("Word document contains a duplicate XML part")
			}
			part, err := readWordXML(ctx, entry)
			if err != nil {
				return "", nil, err
			}
			parts[entry.Name] = part
		}
	}
	root := parts["word/document.xml"]
	if root == nil || root.Name.Local != "document" ||
		(root.Name.Space != "http://schemas.openxmlformats.org/wordprocessingml/2006/main" &&
			root.Name.Space != "http://purl.oclc.org/ooxml/wordprocessingml/main") {
		return "", nil, errors.New("cannot read this Word file; choose a valid .docx document")
	}
	body := root.child("body")
	if body == nil {
		return "", nil, errors.New("Word document has no readable body")
	}
	reader := wordDocumentReader{
		namespace: root.Name.Space,
		links:     make(map[string]string),
		styles:    make(map[string]*wordElement),
		numbering: make(map[string]wordListDefinition),
	}
	if styles := parts["word/styles.xml"]; styles != nil {
		for _, style := range styles.children {
			if style.Name.Local == "style" {
				reader.styles[strings.ToLower(style.attribute("styleId"))] = style
			}
		}
	}
	if numbering := parts["word/numbering.xml"]; numbering != nil {
		abstract := make(map[string]*wordElement)
		for _, definition := range numbering.children {
			if definition.Name.Local == "abstractNum" {
				abstract[definition.attribute("abstractNumId")] = definition
			}
		}
		for _, definition := range numbering.children {
			if definition.Name.Local == "num" {
				reader.numbering[definition.attribute("numId")] = wordListDefinition{
					abstract: abstract[definition.child("abstractNumId").attribute("val")],
					instance: definition,
				}
			}
		}
	}
	if rels := parts["word/_rels/document.xml.rels"]; rels != nil {
		for _, rel := range rels.children {
			if rel.Name.Local != "Relationship" || rel.attribute("TargetMode") != "External" ||
				!strings.HasSuffix(rel.attribute("Type"), "/hyperlink") {
				continue
			}
			if target := documentLinkURL(rel.attribute("Target")); target != "" {
				reader.links[rel.attribute("Id")] = target
			}
		}
	}
	text := reader.blocks(body)
	return text, reader.issues, nil
}

type wordListDefinition struct {
	abstract *wordElement
	instance *wordElement
}

func (list wordListDefinition) format(level string) string {
	if list.instance != nil {
		for _, override := range list.instance.children {
			if override.Name.Local == "lvlOverride" && override.attribute("ilvl") == level {
				if format := override.child("lvl").child("numFmt").attribute("val"); format != "" {
					return format
				}
				break
			}
		}
	}
	if list.abstract != nil {
		for _, format := range list.abstract.children {
			if format.Name.Local == "lvl" && format.attribute("ilvl") == level {
				return format.child("numFmt").attribute("val")
			}
		}
	}
	return ""
}

type wordDocumentReader struct {
	namespace string
	links     map[string]string
	styles    map[string]*wordElement
	numbering map[string]wordListDefinition
	block     int
	issues    []ConversionIssue
}

func (r *wordDocumentReader) issue(reason string) {
	if len(r.issues) < 1000 {
		r.issues = append(r.issues, ConversionIssue{
			Kind: "unreadable", Source: fmt.Sprintf("Word body block %d", r.block), Reason: reason,
		})
	}
}

func (r *wordDocumentReader) blocks(parent *wordElement) string {
	var out strings.Builder
	for _, element := range parent.children {
		if element.Name.Space != r.namespace {
			r.issue("Unsupported Word body content was skipped; provide its requirements as text")
			continue
		}
		switch element.Name.Local {
		case "p":
			r.block++
			out.WriteString(r.paragraph(element, true))
		case "tbl":
			r.block++
			out.WriteString(r.table(element))
		case "sdt":
			if content := element.child("sdtContent"); content != nil {
				out.WriteString(r.blocks(content))
			}
		case "customXml":
			out.WriteString(r.blocks(element))
		case "sectPr", "bookmarkStart", "bookmarkEnd", "proofErr":
		default:
			r.block++
			r.issue("Unsupported Word body content was skipped; provide its requirements as text")
		}
	}
	return out.String()
}

func (r *wordDocumentReader) inline(element *wordElement) string {
	if element.Name.Space != r.namespace {
		r.issue("Embedded Word content was skipped; provide its requirements as text")
		return ""
	}
	switch element.Name.Local {
	case "t":
		return element.text.String()
	case "tab":
		return " "
	case "br", "cr":
		return "\n"
	case "noBreakHyphen":
		return "-"
	case "pPr", "rPr", "instrText", "bookmarkStart", "bookmarkEnd", "proofErr", "lastRenderedPageBreak":
		return ""
	case "drawing", "pict", "object", "altChunk", "footnoteReference", "endnoteReference", "sym":
		r.issue("Embedded Word content or a footnote was skipped; provide its requirements as text")
		return ""
	case "del", "moveFrom":
		return ""
	}
	var text strings.Builder
	for _, child := range element.children {
		text.WriteString(r.inline(child))
	}
	if element.Name.Local == "hyperlink" {
		if link := r.links[element.attribute("id")]; link != "" && text.Len() != 0 {
			return documentLink(text.String(), link)
		}
		if element.attribute("id") != "" {
			r.issue("A Word hyperlink destination could not be read")
		}
	}
	return text.String()
}

// Numbered labels depend on OOXML list counters, overrides, and restart
// settings. Retain the text, but report when an authored label was omitted.
func (r *wordDocumentReader) orderedParagraph(numbering *wordElement, style string) bool {
	numberID := numbering.child("numId").attribute("val")
	level := numbering.child("ilvl").attribute("val")
	for depth := 0; numberID == "" && style != "" && depth < maxDocumentDepth; depth++ {
		definition := r.styles[style]
		props := definition.child("pPr").child("numPr")
		numberID = props.child("numId").attribute("val")
		if level == "" {
			level = props.child("ilvl").attribute("val")
		}
		if numberID == "" && strings.HasPrefix(style, "listnumber") {
			return true
		}
		style = strings.ToLower(definition.child("basedOn").attribute("val"))
	}
	if level == "" {
		level = "0"
	}
	format := r.numbering[numberID].format(level)
	return format != "" && format != "bullet" && format != "none"
}

func (r *wordDocumentReader) paragraph(element *wordElement, escape bool) string {
	text := strings.TrimSpace(r.inline(element))
	if text == "" {
		return ""
	}
	props := element.child("pPr")
	style := strings.ToLower(props.child("pStyle").attribute("val"))
	numbering := props.child("numPr")
	if r.orderedParagraph(numbering, style) {
		r.issue("Word automatic numbering could not be preserved; verify any references to numbered requirements in the original document")
	}
	if escape {
		text = conversionEscapeText(text)
	}
	if style == "title" {
		return "# " + strings.ReplaceAll(text, "\n", " ") + "\n\n"
	}
	if number, ok := strings.CutPrefix(style, "heading"); ok {
		if level, err := strconv.Atoi(number); err == nil && level >= 1 && level <= 6 {
			return strings.Repeat("#", level) + " " + strings.ReplaceAll(text, "\n", " ") + "\n\n"
		}
	}
	if (numbering != nil && numbering.child("numId").attribute("val") != "0") ||
		strings.HasPrefix(style, "listbullet") || strings.HasPrefix(style, "listnumber") {
		level, _ := strconv.Atoi(numbering.child("ilvl").attribute("val"))
		if numbering == nil && len(style) > 0 {
			if n, err := strconv.Atoi(style[len(style)-1:]); err == nil {
				level = n - 1
			}
		}
		indent := strings.Repeat("  ", min(max(level, 0), 8))
		return indent + "- " + strings.ReplaceAll(text, "\n", "\n"+indent+"  ") + "\n\n"
	}
	return text + "\n\n"
}

// Word can wrap whole rows and cells in content controls and revisions.
func (r *wordDocumentReader) tableChildren(parent *wordElement, name string, metadata ...string) []*wordElement {
	var children []*wordElement
	for _, child := range parent.children {
		if child.Name.Space != r.namespace {
			r.issue("Embedded Word table content was skipped; provide its requirements as text")
			continue
		}
		switch child.Name.Local {
		case name:
			children = append(children, child)
		case "sdt":
			if content := child.child("sdtContent"); content != nil {
				children = append(children, r.tableChildren(content, name, metadata...)...)
			}
		case "customXml", "ins", "moveTo":
			children = append(children, r.tableChildren(child, name, metadata...)...)
		case "del", "moveFrom", "bookmarkStart", "bookmarkEnd", "proofErr",
			"commentRangeStart", "commentRangeEnd", "permStart", "permEnd", "customXmlPr":
		default:
			if !slices.Contains(metadata, child.Name.Local) {
				r.issue("Unsupported Word table structure was skipped; provide its requirements as text")
			}
		}
	}
	return children
}

func (r *wordDocumentReader) table(element *wordElement) string {
	var rows [][]conversionTableCell
	type cellPosition struct{ row, cell int }
	merges := make(map[int]cellPosition)
	for _, row := range r.tableChildren(element, "tr", "tblPr", "tblGrid") {
		rowProps := row.child("trPr")
		header := rowProps.child("tblHeader")
		headerEnabled := header != nil && header.attribute("val") != "false" && header.attribute("val") != "0" && header.attribute("val") != "off"
		var cells []conversionTableCell
		column := 0
		for _, cell := range r.tableChildren(row, "tc", "trPr", "tblPrEx") {
			var text strings.Builder
			for _, child := range cell.children {
				if child.Name.Space != r.namespace {
					r.issue("Embedded Word table content was skipped; provide its requirements as text")
					continue
				}
				switch child.Name.Local {
				case "p":
					text.WriteString(r.paragraph(child, false))
				case "sdt":
					if content := child.child("sdtContent"); content != nil {
						text.WriteString(r.blocks(content))
					}
				case "tbl":
					text.WriteString(r.table(child))
				case "tcPr", "bookmarkStart", "bookmarkEnd", "proofErr":
				default:
					r.issue("Embedded Word table content was skipped; provide its requirements as text")
				}
			}
			props := cell.child("tcPr")
			columns, _ := strconv.Atoi(props.child("gridSpan").attribute("val"))
			columns = max(columns, 1)
			if columns > 512 || column > 512-columns {
				r.issue("Word table exceeds the supported column count")
				break
			}
			value := strings.TrimSpace(text.String())
			merge := props.child("vMerge")
			if merge == nil {
				delete(merges, column)
			} else if merge.attribute("val") == "restart" {
				merges[column] = cellPosition{len(rows), len(cells)}
			} else if origin, ok := merges[column]; ok && origin.row < len(rows) {
				first := &rows[origin.row][origin.cell]
				first.rows = max(first.rows, 1) + 1
				if value != "" {
					first.text += "\n" + value
				}
			} else {
				r.issue("A merged Word table cell could not be associated with its starting row")
			}
			cells = append(cells, conversionTableCell{text: value, header: headerEnabled, columns: columns})
			column += columns
		}
		if len(cells) > 0 {
			rows = append(rows, cells)
		}
	}
	return conversionTable(rows)
}
