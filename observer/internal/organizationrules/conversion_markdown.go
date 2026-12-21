package organizationrules

import (
	"bytes"
	"regexp"
	"sort"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"golang.org/x/net/html"
)

type SourceLink struct {
	Label       string `json:"label"`
	Destination string `json:"destination"`
	Line        int    `json:"line"`
}

func conversionSourceHasLink(unit SourceUnit, destination string) bool {
	if destination == "" {
		return false
	}
	for _, link := range unit.Links {
		if link.Destination == destination {
			return true
		}
	}
	return strings.Contains(unit.Text, destination) && (strings.HasPrefix(destination, "https://") || strings.HasPrefix(destination, "http://") || strings.HasPrefix(destination, "/"))
}

type markdownHeading struct {
	level, end int
	title      string
}

type locatedSourceLink struct {
	SourceLink
	offset int
}

type locatedSourceGap struct {
	offset int
	reason string
}

type conversionMarkdownLayout struct {
	headings        map[int]markdownHeading
	tables          map[int]bool
	tableLeadIns    map[int]int
	metricTables    map[int][]conversionMetricRow
	attributeTables map[int]map[string]string
	links           []locatedSourceLink
	gaps            []locatedSourceGap
	listQualifiers  map[int]int
	listEnds        map[int]int
}

// Goldmark's fenced-code Lines omit the fences, including an empty block.
// Record the exact lines accepted by its parser so list extents include them.
type conversionFencedBlocks struct {
	parser.BlockParser
	spans map[ast.Node][2]int
}

func (p *conversionFencedBlocks) Open(parent ast.Node, reader text.Reader, context parser.Context) (ast.Node, parser.State) {
	_, segment := reader.PeekLine()
	node, state := p.BlockParser.Open(parent, reader, context)
	if node != nil {
		p.spans[node] = [2]int{segment.Start, segment.Stop}
	}
	return node, state
}

func (p *conversionFencedBlocks) Continue(node ast.Node, reader text.Reader, context parser.Context) parser.State {
	_, segment := reader.PeekLine()
	state := p.BlockParser.Continue(node, reader, context)
	span := p.spans[node]
	span[1] = segment.Stop
	p.spans[node] = span
	return state
}

func markdownConversionLayout(source string) conversionMarkdownLayout {
	data := []byte(source)
	starts := []int{0}
	for index, value := range data {
		if value == '\n' {
			starts = append(starts, index+1)
		}
	}
	lineAt := func(offset int) int {
		return max(0, sort.Search(len(starts), func(i int) bool { return starts[i] > offset })-1)
	}
	fences := &conversionFencedBlocks{BlockParser: parser.NewFencedCodeBlockParser(), spans: map[ast.Node][2]int{}}
	spans := map[ast.Node][2]int{}
	span := func(node ast.Node) (int, int) {
		if value, found := spans[node]; found {
			return value[0], value[1]
		}
		start, end := len(data), 0
		_ = ast.Walk(node, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
			if !entering {
				return ast.WalkContinue, nil
			}
			if literal, ok := fences.spans[n]; ok {
				start = min(start, literal[0])
				end = max(end, literal[1])
			}
			if n.Type() == ast.TypeBlock {
				for i := 0; i < n.Lines().Len(); i++ {
					segment := n.Lines().At(i)
					start = min(start, segment.Start)
					end = max(end, segment.Stop)
				}
			}
			if n, ok := n.(*ast.Text); ok {
				start = min(start, n.Segment.Start)
				end = max(end, n.Segment.Stop)
			}
			if n, ok := n.(*ast.RawHTML); ok {
				for index := 0; index < n.Segments.Len(); index++ {
					segment := n.Segments.At(index)
					start = min(start, segment.Start)
					end = max(end, segment.Stop)
				}
			}
			return ast.WalkContinue, nil
		})
		spans[node] = [2]int{start, end}
		return start, end
	}
	layout := conversionMarkdownLayout{headings: map[int]markdownHeading{}, tables: map[int]bool{}, tableLeadIns: map[int]int{}, metricTables: map[int][]conversionMetricRow{}, attributeTables: map[int]map[string]string{}, listQualifiers: map[int]int{}, listEnds: map[int]int{}}
	linkBytes := 0
	// Register before Goldmark's default fenced-code parser (priority 700).
	document := goldmark.New(goldmark.WithExtensions(extension.Table), goldmark.WithParserOptions(parser.WithBlockParsers(util.Prioritized(fences, 699)))).Parser().Parse(text.NewReader(data))
	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *ast.List:
			if node.Parent() == document {
				start, end := span(node)
				if start < end {
					layout.listEnds[lineAt(start)] = lineAt(end - 1)
				}
				if following, ok := node.NextSibling().(*ast.Paragraph); ok {
					if following.Lines().Len() > 0 {
						first := following.Lines().At(0)
						if strings.HasSuffix(strings.TrimSpace(string(first.Value(data))), ":") {
							break
						}
					}
					start, _ := span(node)
					_, end := span(following)
					if start < end {
						layout.listQualifiers[lineAt(start)] = lineAt(end - 1)
					}
				}
			}
		case *ast.Image:
			if conversionReadableBadge(node.Destination, node.Text(data)) {
				break
			}
			start, end := span(node)
			if start >= end {
				start, end = span(node.Parent())
			}
			if start < end {
				layout.gaps = append(layout.gaps, locatedSourceGap{offset: start, reason: "embedded image was not read; provide its requirements as text"})
			}
		case *ast.RawHTML, *ast.HTMLBlock:
			if conversionHTMLHasMedia(node.Text(data)) {
				start, end := span(node)
				if start < end {
					layout.gaps = append(layout.gaps, locatedSourceGap{offset: start, reason: "embedded media was not read; provide its requirements as text"})
				}
			}
		case *ast.Heading:
			if node.Parent() != document {
				break
			}
			start, end := span(node)
			if start >= end {
				break
			}
			first, last := lineAt(start), lineAt(end-1)
			if last+1 < len(starts) && !strings.HasPrefix(strings.TrimSpace(source[starts[first]:]), "#") {
				stop := len(data)
				if last+2 < len(starts) {
					stop = starts[last+2]
				}
				underline := strings.TrimSpace(string(data[starts[last+1]:stop]))
				if underline != "" && (strings.Trim(underline, "=") == "" || strings.Trim(underline, "-") == "") {
					last++
				}
			}
			layout.headings[first] = markdownHeading{level: node.Level, end: last, title: strings.Join(strings.Fields(string(node.Text(data))), " ")}
		case *extast.Table:
			start, end := span(node)
			if start < end {
				first, last := lineAt(start), lineAt(end-1)
				for line := first; line <= last; line++ {
					layout.tables[line] = true
				}
				if rows := conversionMetricTableRows(node, data); len(rows) > 0 {
					layout.metricTables[first] = rows
				}
				if types := conversionAttributeTableTypes(node, data); len(types) > 0 {
					layout.attributeTables[first] = types
				}
				// Keep an explicit pointer to the adjacent table with its rows.
				if lead, ok := node.PreviousSibling().(*ast.Paragraph); ok && node.Parent() == document {
					leadStart, leadEnd := span(lead)
					if leadStart < leadEnd && conversionTablePointer.Match(data[leadStart:leadEnd]) {
						layout.tableLeadIns[lineAt(leadStart)] = last
					}
				}
			}
		case *ast.Link:
			start, end := span(node)
			if start < end {
				label := node.Text(data)
				// Repeated reference anchors can otherwise expand a small source
				// into an unbounded amount of model context.
				if linkBytes+len(label)+len(node.Destination) > 64*1024 {
					layout.gaps = append(layout.gaps, locatedSourceGap{offset: start, reason: "resolved link context exceeds the conversion limit; review referenced requirements"})
					break
				}
				linkBytes += len(label) + len(node.Destination)
				layout.links = append(layout.links, locatedSourceLink{SourceLink: SourceLink{Label: string(label), Destination: string(node.Destination), Line: lineAt(start) + 1}, offset: start})
			}
		}
		return ast.WalkContinue, nil
	})
	sort.SliceStable(layout.gaps, func(i, j int) bool { return layout.gaps[i].offset < layout.gaps[j].offset })
	return layout
}

var conversionTablePointer = regexp.MustCompile(`(?i)\b(?:following (?:[a-z]+ ){0,2}table|(?:[a-z]+ )?table below)\b`)

// This static badge format encodes its complete label in both the URL and alt
// text. Other images still need their contents to be supplied as source text.
var conversionStaticTextBadge = regexp.MustCompile(`^https://img\.shields\.io/badge/-?([a-z0-9]+)-[a-z0-9]+$`)

func conversionReadableBadge(destination, alt []byte) bool {
	match := conversionStaticTextBadge.FindSubmatch(destination)
	if len(match) != 2 {
		return false
	}
	label := strings.TrimSpace(string(alt))
	if strings.EqualFold(string(match[1]), label) {
		return true
	}
	// Some static badges use initials while their alt text spells out the label.
	words := strings.Fields(label)
	if len(words) < 2 || len(words) != len(match[1]) {
		return false
	}
	var initials strings.Builder
	for _, word := range words {
		initials.WriteByte(word[0])
	}
	return strings.EqualFold(string(match[1]), initials.String())
}

type conversionMetricRow struct {
	Name                     string `json:"name"`
	DataType                 string `json:"dataType,omitempty"`
	InstrumentType           string `json:"instrumentType,omitempty"`
	Unit                     string `json:"unit,omitempty"`
	Temporality              string `json:"temporality,omitempty"`
	Monotonic                *bool  `json:"monotonic,omitempty"`
	hasUnitColumn            bool
	hasTypeColumn            bool
	hasTemporalityColumn     bool
	hasMonotonicColumn       bool
	needsAggregationGuidance bool
	definitionOnly           bool
}

func conversionAttributeTableTypes(table *extast.Table, source []byte) map[string]string {
	header, ok := table.FirstChild().(*extast.TableHeader)
	if !ok {
		return nil
	}
	keyColumn, typeColumn := -1, -1
	for i, cell := 0, header.FirstChild(); cell != nil; i, cell = i+1, cell.NextSibling() {
		switch strings.ToLower(strings.Join(strings.Fields(string(cell.Text(source))), " ")) {
		case "key", "attribute", "attribute key":
			keyColumn = i
		case "value type":
			typeColumn = i
		}
	}
	if keyColumn < 0 || typeColumn < 0 {
		return nil
	}
	types := map[string]string{}
	for row := header.NextSibling(); row != nil; row = row.NextSibling() {
		key, declared := "", ""
		for i, cell := 0, row.FirstChild(); cell != nil; i, cell = i+1, cell.NextSibling() {
			switch i {
			case keyColumn:
				key = strings.TrimSpace(string(cell.Text(source)))
			case typeColumn:
				declared = strings.ToLower(strings.TrimSpace(string(cell.Text(source))))
			}
		}
		if key == "" || declared == "" {
			continue
		}
		if declared == "int" {
			declared = "integer"
		}
		if declared == "bool" {
			declared = "boolean"
		}
		addConversionAttributeType(types, key, declared)
	}
	return types
}

func addConversionAttributeType(types map[string]string, key, declared string) {
	if existing, seen := types[key]; seen && existing != declared {
		// Conflicting declarations cannot establish a trusted scalar type.
		types[key] = ""
		return
	}
	types[key] = declared
}

func conversionMetricTableRows(table *extast.Table, source []byte) []conversionMetricRow {
	header, ok := table.FirstChild().(*extast.TableHeader)
	if !ok {
		return nil
	}
	nameColumn, unitColumn, typeColumn := -1, -1, -1
	temporalityColumn, monotonicColumn := -1, -1
	metricHeader, instrumentColumn := false, false
	for index, cell := 0, header.FirstChild(); cell != nil; index, cell = index+1, cell.NextSibling() {
		label := strings.ToLower(strings.Join(strings.Fields(string(cell.Text(source))), " "))
		switch label {
		case "metric", "metric name":
			metricHeader = true
			fallthrough
		case "name":
			nameColumn = index
		case "unit", "unit (ucum)":
			unitColumn = index
		case "temporality", "aggregation temporality":
			temporalityColumn = index
		case "monotonic":
			monotonicColumn = index
		case "instrument type", "metric type", "data type", "type":
			typeColumn = index
			instrumentColumn = label == "instrument type"
			metricHeader = metricHeader || label == "instrument type" || label == "metric type"
		}
	}
	if nameColumn < 0 || (unitColumn < 0 && typeColumn < 0) || (!metricHeader && unitColumn < 0) {
		return nil
	}
	definitionOnly := header.ChildCount() == 3 && nameColumn >= 0 && unitColumn >= 0 && typeColumn >= 0
	var rows []conversionMetricRow
	for row := header.NextSibling(); row != nil; row = row.NextSibling() {
		candidate := conversionMetricRow{
			definitionOnly: definitionOnly,
			hasUnitColumn:  unitColumn >= 0, hasTypeColumn: typeColumn >= 0,
			hasTemporalityColumn: temporalityColumn >= 0, hasMonotonicColumn: monotonicColumn >= 0,
		}
		for index, cell := 0, row.FirstChild(); cell != nil; index, cell = index+1, cell.NextSibling() {
			value := strings.TrimSpace(string(cell.Text(source)))
			switch index {
			case nameColumn:
				candidate.Name = value
			case unitColumn:
				candidate.Unit = value
			case temporalityColumn:
				if value := strings.ToLower(value); value == "delta" || value == "cumulative" {
					candidate.Temporality = value
				} else if value != "" && value != "-" && value != "—" {
					candidate.needsAggregationGuidance = true
				}
			case monotonicColumn:
				switch strings.ToLower(value) {
				case "true", "monotonic":
					candidate.Monotonic = new(true)
				case "false", "non-monotonic":
					candidate.Monotonic = new(false)
				case "", "-", "—":
				default:
					candidate.needsAggregationGuidance = true
				}
			case typeColumn:
				switch kind := strings.ToLower(value); kind {
				case "gauge", "histogram":
					if instrumentColumn {
						candidate.InstrumentType = value
					} else {
						candidate.DataType = kind
					}
				case "exponential_histogram", "sum":
					candidate.DataType = kind
				case "counter", "updowncounter", "asynchronous counter", "asynchronous updowncounter", "asynchronous gauge",
					"observable counter", "observable updowncounter", "observable gauge":
					candidate.InstrumentType = value
				}
			}
		}
		if candidate.Name != "" {
			rows = append(rows, candidate)
		}
	}
	return rows
}

func conversionHTMLHasMedia(content []byte) bool {
	tokens := html.NewTokenizer(bytes.NewReader(content))
	for {
		switch tokens.Next() {
		case html.ErrorToken:
			return false
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := tokens.TagName()
			switch string(name) {
			case "img", "iframe", "object", "embed", "video", "audio", "svg", "canvas", "picture":
				return true
			}
		}
	}
}
