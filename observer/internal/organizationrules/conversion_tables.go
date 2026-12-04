package organizationrules

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

type conversionTableCell struct {
	text          string
	header        bool
	columns, rows int
}

// Simple tables remain Markdown. Rich cells use one fenced, labelled table
// so code, lists, conditions, and row boundaries survive source-unit splitting.
func conversionTable(rows [][]conversionTableCell) string {
	if len(rows) == 0 {
		return ""
	}
	complex, spans := false, false
	for _, row := range rows {
		for _, cell := range row {
			spans = spans || cell.columns > 1 || cell.rows > 1
			complex = complex || strings.ContainsAny(strings.TrimSpace(cell.text), "\n|")
		}
	}
	complex = complex || spans
	headers := len(rows[0]) > 0
	for _, cell := range rows[0] {
		headers = headers && cell.header && !strings.Contains(strings.TrimSpace(cell.text), "\n")
	}
	var out strings.Builder
	if !complex {
		for index, row := range rows {
			out.WriteString("| ")
			for i, cell := range row {
				if i > 0 {
					out.WriteString(" | ")
				}
				out.WriteString(strings.TrimSpace(cell.text))
			}
			out.WriteString(" |\n")
			if index == 0 && headers {
				out.WriteString("|" + strings.Repeat(" --- |", len(row)) + "\n")
			}
		}
		return out.String() + "\n"
	}
	if headers {
		var labels []string
		for _, cell := range rows[0] {
			labels = append(labels, strings.TrimSpace(cell.text))
		}
		out.WriteString("Columns: " + strings.Join(labels, " | ") + "\n")
	}
	for index, row := range rows {
		if index == 0 && headers {
			continue
		}
		fmt.Fprintf(&out, "Row %d:\n", index+1)
		for column, cell := range row {
			label := fmt.Sprintf("Cell %d", column+1)
			if headers && !spans && column < len(rows[0]) {
				label = strings.TrimSpace(rows[0][column].text)
			}
			if cell.columns > 1 {
				label += fmt.Sprintf(" (spans %d columns)", cell.columns)
			}
			if cell.rows > 1 {
				label += fmt.Sprintf(" (spans %d rows)", cell.rows)
			}
			out.WriteString(label + ":\n" + strings.TrimSpace(cell.text) + "\n")
		}
	}
	literal := strings.TrimSuffix(out.String(), "\n")
	fence := conversionLiteralFence(literal)
	return fence + "table\n" + literal + "\n" + fence + "\n\n"
}

func htmlConversionTable(table *html.Node, depth int, render func(*html.Node, int) string) string {
	var rows [][]conversionTableCell
	var captions []string
	var collect func(*html.Node, int)
	collect = func(node *html.Node, depth int) {
		if depth > maxDocumentDepth || (node != table && node.Type == html.ElementNode && node.Data == "table") {
			return
		}
		if node.Type == html.ElementNode && node.Data == "caption" {
			captions = append(captions, render(node, depth))
			return
		}
		if node.Type == html.ElementNode && node.Data == "tr" {
			var cells []conversionTableCell
			for cell := node.FirstChild; cell != nil; cell = cell.NextSibling {
				if cell.Type != html.ElementNode || (cell.Data != "td" && cell.Data != "th") {
					continue
				}
				columns, _ := strconv.Atoi(confluenceAttribute(cell, "colspan"))
				rowspan, _ := strconv.Atoi(confluenceAttribute(cell, "rowspan"))
				cells = append(cells, conversionTableCell{text: render(cell, depth+1), header: cell.Data == "th", columns: columns, rows: rowspan})
			}
			if len(cells) > 0 {
				rows = append(rows, cells)
			}
			return
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			collect(child, depth+1)
		}
	}
	collect(table, depth)
	text := conversionTable(rows)
	if len(captions) > 0 {
		literal := strings.TrimSpace(strings.Join(captions, "\n") + "\n" + text)
		fence := conversionLiteralFence(literal)
		return fence + "table\n" + literal + "\n" + fence + "\n\n"
	}
	return text
}

func adfConversionTable(content []json.RawMessage, depth int, render func(json.RawMessage, int, int, bool) (string, error)) (string, error) {
	var rows [][]conversionTableCell
	for _, rawRow := range content {
		var row struct {
			Type    string            `json:"type"`
			Content []json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(rawRow, &row); err != nil {
			return "", err
		}
		if row.Type != "tableRow" {
			return "", fmt.Errorf("unsupported ADF table row %q", row.Type)
		}
		var cells []conversionTableCell
		for _, rawCell := range row.Content {
			var cell struct {
				Type    string            `json:"type"`
				Content []json.RawMessage `json:"content"`
				Attrs   struct {
					Colspan int `json:"colspan"`
					Rowspan int `json:"rowspan"`
				} `json:"attrs"`
			}
			if err := json.Unmarshal(rawCell, &cell); err != nil {
				return "", err
			}
			if cell.Type != "tableCell" && cell.Type != "tableHeader" {
				return "", fmt.Errorf("unsupported ADF table cell %q", cell.Type)
			}
			var text strings.Builder
			for _, child := range cell.Content {
				value, err := render(child, depth+3, 0, false)
				if err != nil {
					return "", err
				}
				text.WriteString(value)
			}
			cells = append(cells, conversionTableCell{text: text.String(), header: cell.Type == "tableHeader", columns: cell.Attrs.Colspan, rows: cell.Attrs.Rowspan})
		}
		if len(cells) > 0 {
			rows = append(rows, cells)
		}
	}
	return conversionTable(rows), nil
}
