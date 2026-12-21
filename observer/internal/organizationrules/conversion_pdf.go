package organizationrules

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	"github.com/giraffesyo/pdf"
)

const maxPDFPages = 80

var errPDFTextLimit = errors.New("extracted PDF text exceeds 1 MiB")

var pdfListMarker = regexp.MustCompile(`^(?:[•◦●▪‣·–]\s*|(?:[-*]|[0-9]{1,3}[.)])\s+)`)
var pdfPageNumber = regexp.MustCompile(`(?i)^page \d+(?: of \d+)?$`)
var pdfTableIntroduction = regexp.MustCompile(`(?i)\b(?:(?:this|the following) (?:table|chart)|(?:table|chart) below)\b`)

func readPDFDocument(ctx context.Context, data []byte) (string, []ConversionIssue, error) {
	var out strings.Builder
	var issues []ConversionIssue
	report := func(page int, reason string) {
		location := "PDF"
		if page > 0 {
			location = fmt.Sprintf("PDF page %d", page)
		}
		issues = append(issues, ConversionIssue{Kind: "unreadable", Source: location, Reason: reason})
	}
	document, err := pdf.ExtractPages(ctx, bytes.NewReader(data), int64(len(data)), pdf.Options{
		Pages:              []pdf.PageRange{{First: 1, Last: maxPDFPages}},
		Concurrency:        1,
		IncludeImages:      true,
		IncludeAnnotations: true,
		Limits: pdf.Limits{
			MaxStreamBytes:       8 * MaxDocumentBytes,
			MaxOperatorsPerPage:  150_000,
			MaxGlyphsPerPage:     30_000,
			MaxFormDepth:         12,
			MaxImagesPerPage:     200,
			MaxImageBytesPerPage: 2 * MaxDocumentBytes,
		},
	}, func(page pdf.Page) error {
		if len(page.Glyphs) == 0 {
			if page.ImageCount > 0 {
				report(page.Number, "Image-only PDF page needs OCR; upload a text-searchable copy")
			} else {
				report(page.Number, "No selectable text was found on this PDF page. If it contains requirements, upload a text-searchable copy.")
			}
			return nil
		}
		if pdfHasUnreadImage(page) {
			report(page.Number, "Part of this PDF page is an image without enough selectable text. Upload a text-searchable copy or provide the requirements as text.")
		}
		links, missingLinks := pdfPageLinks(page)
		text, uncertain := formatPDFPage(page, links)
		for _, link := range links {
			missingLinks = missingLinks || !link.read
		}
		if missingLinks {
			report(page.Number, "A PDF link could not be associated with readable text; verify the linked requirements in the original document")
		}
		if uncertain {
			report(page.Number, "Some PDF columns or text directions could not be interpreted reliably; compare this page with the extracted text")
		}
		if strings.TrimSpace(text) == "" {
			report(page.Number, "PDF page contains no readable text")
			return nil
		}
		if out.Len()+len(text)+32 > MaxDocumentBytes {
			return errPDFTextLimit
		}
		fmt.Fprintf(&out, "## Page %d\n\n%s\n\n", page.Number, strings.TrimSpace(text))
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		if errors.Is(err, errPDFTextLimit) {
			return "", nil, errPDFTextLimit
		}
		return "", nil, errors.New("cannot read this PDF; choose a valid, unlocked, text-searchable PDF within the supported size")
	}
	if document.PageCount > maxPDFPages {
		report(0, fmt.Sprintf("PDF exceeds %d pages; split it into smaller documents to read the remaining pages", maxPDFPages))
	}
	warned := make(map[int]bool)
	for _, warning := range document.Warnings {
		if !warned[warning.Page] {
			warned[warning.Page] = true
			report(warning.Page, "Some PDF content could not be extracted; provide a text-searchable copy or a Word document")
		}
	}
	return out.String(), issues, nil
}

func pdfHasUnreadImage(page pdf.Page) bool {
	box := page.CropBox
	width, height := box.MaxX-box.MinX, box.MaxY-box.MinY
	if width <= 0 || height <= 0 {
		box = page.MediaBox
		width, height = box.MaxX-box.MinX, box.MaxY-box.MinY
	}
	if width <= 0 || height <= 0 {
		return len(page.Images) > 0
	}
	for _, image := range page.Images {
		bounds := image.Bounds()
		left, right := max(bounds.MinX, box.MinX), min(bounds.MaxX, box.MaxX)
		bottom, top := max(bounds.MinY, box.MinY), min(bounds.MaxY, box.MaxY)
		imageWidth, imageHeight := right-left, top-bottom
		// Skip small graphics such as logos. Use the image's displayed area.
		if imageWidth < width/4 || imageHeight < height/10 || imageWidth*imageHeight < width*height/20 {
			continue
		}
		minX, maxX, minY, maxY := right, left, top, bottom
		for _, glyph := range page.Glyphs {
			if glyph.X < left || glyph.X > right || glyph.Y < bottom || glyph.Y > top ||
				strings.TrimSpace(glyph.Text) == "" {
				continue
			}
			minX, maxX = min(minX, glyph.X), max(maxX, glyph.X)
			minY, maxY = min(minY, glyph.Y), max(maxY, glyph.Y)
		}
		// A heading or caption alone does not make an image's body searchable.
		if maxX-minX < imageWidth/4 || maxY-minY < imageHeight/3 {
			return true
		}
	}
	return false
}

type pdfTextCell struct {
	x    float64
	text string
}

type pdfTextLine struct {
	y, size float64
	cells   []pdfTextCell
}

type pdfLink struct {
	bounds pdf.Rect
	target string
	read   bool
}

func pdfPageLinks(page pdf.Page) ([]pdfLink, bool) {
	const maxLinksPerPage = 200
	var links []pdfLink
	missing := false
	for _, annotation := range page.Annotations {
		if annotation.Subtype != "Link" || annotation.URL == "" {
			continue
		}
		target := documentLinkURL(annotation.URL)
		if target == "" || len(links) >= maxLinksPerPage {
			missing = true
			continue
		}
		links = append(links, pdfLink{bounds: annotation.Rect, target: target})
	}
	return links, missing
}

func pdfGlyphLink(glyph pdf.Glyph, links []pdfLink) *pdfLink {
	x := glyph.X + glyph.Advance/2
	for i := range links {
		bounds := links[i].bounds
		if x >= bounds.MinX && x <= bounds.MaxX && glyph.Y >= bounds.MinY && glyph.Y <= bounds.MaxY {
			return &links[i]
		}
	}
	return nil
}

func formatPDFPage(page pdf.Page, links []pdfLink) (string, bool) {
	// PDF has no common table model. Keep geometrically aligned rows together
	// and leave wrapping or irregular columns visible for review.
	glyphs := make([]pdf.Glyph, 0, len(page.Glyphs))
	for _, glyph := range page.Glyphs {
		if strings.TrimSpace(glyph.Text) == "" {
			continue
		}
		if glyph.Direction.X < 0.98 || math.Abs(glyph.Direction.Y) > 0.1 {
			return conversionEscapeText(page.Text()), true
		}
		glyphs = append(glyphs, glyph)
	}
	sort.SliceStable(glyphs, func(i, j int) bool { return glyphs[i].Y > glyphs[j].Y })
	var lines []pdfTextLine
	for first := 0; first < len(glyphs); {
		line := pdfTextLine{y: glyphs[first].Y, size: max(glyphs[first].Size, 1)}
		last := first + 1
		for last < len(glyphs) && line.y-glyphs[last].Y <= min(line.size*0.24, 2.5) {
			last++
		}
		line.cells = pdfLineCells(glyphs[first:last], links)
		lines = append(lines, line)
		first = last
	}
	var out strings.Builder
	uncertain := false
	for i := 0; i < len(lines); {
		line := lines[i]
		if i > 0 {
			previous := lines[i-1]
			// Separate larger headings from body text even in tightly spaced PDFs.
			if previous.y-line.y > 1.45*max(previous.size, line.size) ||
				max(previous.size, line.size) >= 1.4*min(previous.size, line.size) {
				out.WriteByte('\n')
			}
		}
		if len(line.cells) > 1 && pdfListMarker.FindString(line.cells[0].text+" ") == "" {
			rows, end := pdfTableAt(lines, i)
			if len(rows) >= 2 {
				// Aligned baselines also occur in side-by-side paragraphs.
				uncertain = uncertain || !pdfHasTableContext(lines, i)
				out.WriteByte('\n')
				out.WriteString(conversionTable(rows))
				i = end
				continue
			}
			last := line.cells[len(line.cells)-1].text
			if !pdfPageNumber.MatchString(last) {
				uncertain = true
			}
		}
		parts := make([]string, 0, len(line.cells))
		for _, cell := range line.cells {
			parts = append(parts, cell.text)
		}
		text := strings.Join(parts, " ")
		if marker := pdfListMarker.FindString(text); marker != "" {
			if marker[0] >= '0' && marker[0] <= '9' {
				out.WriteString(strings.TrimSpace(marker) + " ")
			} else {
				out.WriteString("- ")
			}
			out.WriteString(conversionEscapeText(strings.TrimSpace(text[len(marker):])))
			first := line.cells[0].text
			if len(line.cells) > 1 && strings.TrimSpace(pdfListMarker.FindString(first+" ")) == first {
				for i+1 < len(lines) {
					next := lines[i+1]
					if len(next.cells) != 1 || line.y-next.y > 1.4*line.size ||
						math.Abs(next.cells[0].x-line.cells[1].x) > 3 || pdfListMarker.MatchString(next.cells[0].text) {
						break
					}
					out.WriteString(" " + next.cells[0].text)
					line.y = next.y
					i++
				}
			}
		} else {
			out.WriteString(conversionEscapeText(text))
		}
		out.WriteByte('\n')
		i++
	}
	return out.String(), uncertain
}

func pdfLineCells(glyphs []pdf.Glyph, links []pdfLink) []pdfTextCell {
	sort.SliceStable(glyphs, func(i, j int) bool { return glyphs[i].X < glyphs[j].X })
	var cells []pdfTextCell
	x := glyphs[0].X
	var text, label strings.Builder
	var link *pdfLink
	previous := glyphs[0]
	closeLink := func() {
		if link != nil {
			text.WriteString(documentLink(label.String(), link.target))
			link.read = true
			label.Reset()
		}
	}
	for i, glyph := range glyphs {
		nextLink := pdfGlyphLink(glyph, links)
		if i > 0 {
			size := max(previous.Size, glyph.Size, 1)
			gap := glyph.X - previous.Baseline().End.X
			if glyph.Text == previous.Text && math.Abs(glyph.X-previous.X) < size*0.1 {
				continue
			}
			switch {
			case gap > max(8, size*0.8):
				closeLink()
				link = nil
				cells = append(cells, pdfTextCell{x: x, text: text.String()})
				x = glyph.X
				text.Reset()
			case nextLink != link:
				closeLink()
				link = nil
				if gap > size*0.13 {
					text.WriteByte(' ')
				}
			case gap > size*0.13:
				if link != nil {
					label.WriteByte(' ')
				} else {
					text.WriteByte(' ')
				}
			}
		}
		link = nextLink
		if link != nil {
			label.WriteString(glyph.Text)
		} else {
			text.WriteString(glyph.Text)
		}
		previous = glyph
	}
	closeLink()
	return append(cells, pdfTextCell{x: x, text: text.String()})
}

func pdfTableAt(lines []pdfTextLine, start int) ([][]conversionTableCell, int) {
	first := lines[start]
	var rows [][]conversionTableCell
	index := start
	for ; index < len(lines); index++ {
		line := lines[index]
		if index > start && lines[index-1].y-line.y > 2.6*max(first.size, line.size) {
			break
		}
		if pdfCellsAligned(first.cells, line.cells) {
			cells := make([]conversionTableCell, 0, len(line.cells))
			for _, cell := range line.cells {
				cells = append(cells, conversionTableCell{text: cell.text, header: index == start && pdfMetricHeader(first.cells)})
			}
			rows = append(rows, cells)
			continue
		}
		// A wrapped cell starts at a previously established non-leading
		// column. Keep the line with that cell and retain its source text.
		if len(rows) < 2 || len(line.cells) != 1 || lines[index-1].y-line.y > 1.35*first.size {
			break
		}
		column := -1
		for cell := 1; cell < len(first.cells); cell++ {
			if math.Abs(line.cells[0].x-first.cells[cell].x) <= 3 {
				column = cell
				break
			}
		}
		if column < 0 {
			break
		}
		rows[len(rows)-1][column].text += "\n" + line.cells[0].text
	}
	return rows, index
}

func pdfCellsAligned(first, next []pdfTextCell) bool {
	if len(first) != len(next) {
		return false
	}
	for i := range first {
		if math.Abs(first[i].x-next[i].x) > 8 {
			return false
		}
	}
	return true
}

func pdfMetricHeader(cells []pdfTextCell) bool {
	name, field := false, false
	for _, cell := range cells {
		switch strings.ToLower(cell.text) {
		case "metric", "metric name", "instrument name":
			name = true
		case "unit", "instrument", "type", "data type", "temporality":
			field = true
		}
	}
	return name && field
}

func pdfLabeledColumns(cells []pdfTextCell) bool {
	for _, cell := range cells {
		if !strings.HasSuffix(cell.text, ":") {
			return false
		}
	}
	return true
}

func pdfHasTableContext(lines []pdfTextLine, start int) bool {
	first := lines[start]
	if pdfMetricHeader(first.cells) || pdfLabeledColumns(first.cells) {
		return true
	}
	var introduction string
	// Look only at the neighboring prose, bounded by spacing and other columns.
	for i := start - 1; i >= max(0, start-4); i-- {
		line := lines[i]
		if len(line.cells) != 1 || line.y-lines[i+1].y > 4*max(line.size, first.size) {
			break
		}
		introduction = line.cells[0].text + " " + introduction
	}
	return pdfTableIntroduction.MatchString(introduction)
}
