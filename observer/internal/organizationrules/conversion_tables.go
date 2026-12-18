package organizationrules

import (
	"encoding/json"
	"fmt"
	"golang.org/x/net/html"
	"strconv"
	"strings"
)

type conversionTableCell struct {
	text          string
	header        bool
	columns, rows int
}

func conversionTableComplex(rows [][]conversionTableCell) (bool, bool) {
	complex, spans := false, false
	for _, row := range rows {
		for _, cell := range row {
			spans = spans || cell.columns > 1 || cell.rows > 1
			complex = complex || strings.ContainsAny(strings.TrimSpace(cell.text), "\n|")
		}
	}
	complex = complex || spans
	return complex, spans
}

func conversionTable(rows [][]conversionTableCell) string {
	if len(rows) == 0 {
		return ""
	}
	complex, spans := conversionTableComplex(rows)

	headers := !spans && len(rows[0]) > 0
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
			if cell.header && !headers {
				label = fmt.Sprintf("Header %d", column+1)
			}
			if headers && column < len(rows[0]) {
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
	fence := conversionBlockFence(literal, ':')
	return fence + "table\n" + literal + "\n" + fence + "\n\n"
}

func htmlConversionTable(table *html.Node, depth int, render func(*html.Node, int, bool) string) string {
	var rows [][]conversionTableCell
	var captions []string
	remainingRows := map[*html.Node]int{}
	var collect func(*html.Node, int, bool)
	collect = func(node *html.Node, depth int, escape bool) {
		if depth > maxDocumentDepth || (node != table && node.Type == html.ElementNode && node.Data == "table") {
			return
		}
		if node.Type == html.ElementNode && node.Data == "caption" {
			captions = append(captions, render(node, depth, true))
			return
		}
		if node.Type == html.ElementNode && node.Data == "tr" {
			var cells []conversionTableCell
			for cell := node.FirstChild; cell != nil; cell = cell.NextSibling {
				if cell.Type != html.ElementNode || (cell.Data != "td" && cell.Data != "th") {
					continue
				}
				columns, _ := strconv.Atoi(strings.TrimSpace(confluenceAttribute(cell, "colspan")))
				rowspan, spanErr := strconv.Atoi(strings.TrimSpace(confluenceAttribute(cell, "rowspan")))
				if spanErr == nil && rowspan == 0 && node.Parent != nil {
					if _, counted := remainingRows[node]; !counted {
						count := 0
						for sibling := node.Parent.LastChild; sibling != nil; sibling = sibling.PrevSibling {
							if sibling.Type == html.ElementNode && sibling.Data == "tr" {
								count++
								remainingRows[sibling] = count
							}
						}
					}
					rowspan = remainingRows[node]
				}
				cells = append(cells, conversionTableCell{text: render(cell, depth+1, escape), header: cell.Data == "th", columns: columns, rows: rowspan})
			}
			if len(cells) > 0 {
				rows = append(rows, cells)
			}
			return
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			collect(child, depth+1, escape)
		}
	}
	collect(table, depth, true)
	// Simple pipe-table cells are inline; structured cells keep block escaping.
	if complex, _ := conversionTableComplex(rows); !complex {
		rows, captions = nil, nil
		collect(table, depth, false)
	}
	text := conversionTable(rows)
	if len(captions) > 0 {
		literal := strings.TrimSpace(strings.Join(captions, "\n") + "\n" + text)
		fence := conversionBlockFence(literal, ':')
		return fence + "table\n" + literal + "\n" + fence + "\n\n"
	}
	return text
}

func adfConversionTable(content []json.RawMessage, depth int, render func(json.RawMessage, int, int, bool, bool) (string, error)) (string, error) {
	rows, err := adfConversionTableRows(content, depth, true, render)
	if err != nil {
		return "", err
	}
	if complex, _ := conversionTableComplex(rows); !complex {
		rows, err = adfConversionTableRows(content, depth, false, render)
		if err != nil {
			return "", err
		}
	}
	return conversionTable(rows), nil
}

func adfConversionTableRows(content []json.RawMessage, depth int, escape bool, render func(json.RawMessage, int, int, bool, bool) (string, error)) ([][]conversionTableCell, error) {
	var rows [][]conversionTableCell
	for _, rawRow := range content {
		var row struct {
			Type    string            `json:"type"`
			Content []json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(rawRow, &row); err != nil {
			return nil, err
		}
		if row.Type != "tableRow" {
			return nil, fmt.Errorf("unsupported ADF table row %q", row.Type)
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
				return nil, err
			}
			if cell.Type != "tableCell" && cell.Type != "tableHeader" {
				return nil, fmt.Errorf("unsupported ADF table cell %q", cell.Type)
			}
			var text strings.Builder
			for _, child := range cell.Content {
				value, err := render(child, depth+3, 0, false, escape)
				if err != nil {
					return nil, err
				}
				text.WriteString(value)
			}
			cells = append(cells, conversionTableCell{text: text.String(), header: cell.Type == "tableHeader", columns: cell.Attrs.Colspan, rows: cell.Attrs.Rowspan})
		}
		if len(cells) > 0 {
			rows = append(rows, cells)
		}
	}
	return rows, nil
}
