package organizationrules

import (
	"sort"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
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
	headings map[int]markdownHeading
	tables   map[int]bool
	links    []locatedSourceLink
	gaps     []locatedSourceGap
}

// Parse structure without rewriting source, so excerpts keep exact byte offsets.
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
	span := func(node ast.Node) (int, int) {
		start, end := len(data), 0
		_ = ast.Walk(node, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
			if !entering {
				return ast.WalkContinue, nil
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
			return ast.WalkContinue, nil
		})
		return start, end
	}
	layout := conversionMarkdownLayout{headings: map[int]markdownHeading{}, tables: map[int]bool{}}
	linkBytes := 0
	document := goldmark.New(goldmark.WithExtensions(extension.Table)).Parser().Parse(text.NewReader(data))
	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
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
				for line := lineAt(start); line <= lineAt(end-1); line++ {
					layout.tables[line] = true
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
	return layout
}
