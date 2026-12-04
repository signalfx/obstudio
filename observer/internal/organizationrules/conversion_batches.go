package organizationrules

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"
)

type SourceUnit struct {
	ID           string       `json:"id"`
	Line         int          `json:"line"`
	Start        int          `json:"start"`
	End          int          `json:"end"`
	Text         string       `json:"text"`
	Section      string       `json:"section,omitempty"`
	Heading      string       `json:"-"`
	Quoted       bool         `json:"quoted,omitempty"`
	Links        []SourceLink `json:"links,omitempty"`
	ContextIssue string       `json:"contextIssue,omitempty"`
}

const conversionBatchMaxBytes = 3000

const conversionBatchMaxUnits = 8

var conversionBareListItem = regexp.MustCompile("^(?:[-+*]|[0-9]+[.)])\\s+`?[\\pL\\pN_][\\pL\\pN_.:/-]*`?$")

func conversionUnits(text string) []SourceUnit {
	layout := markdownConversionLayout(text)
	type sourceLine struct {
		text           string
		offset, number int
	}
	var lines []sourceLine
	offset := 0
	for index, raw := range strings.SplitAfter(text, "\n") {
		lines = append(lines, sourceLine{text: raw, offset: offset, number: index + 1})
		offset += len(raw)
	}
	var units []SourceUnit
	linkIndex, gapIndex := 0, 0
	seen := map[string]int{}
	var headings [7]string
	isList := func(line string) bool {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") || strings.HasPrefix(line, "+ ") || strings.HasPrefix(line, "> ") {
			return true
		}
		for index, char := range line {
			if char >= '0' && char <= '9' {
				continue
			}
			return index > 0 && (char == '.' || char == ')') && len(line) > index+1 && line[index+1] == ' '
		}
		return false
	}
	levelAt := func(index int) int {
		if heading, ok := layout.headings[index]; ok {
			return heading.level
		}
		return 0
	}
	tableAt := func(index int) bool {
		return layout.tables[index] || strings.HasPrefix(strings.TrimSpace(lines[index].text), "|")
	}
	for index := 0; index < len(lines); {
		line := lines[index]
		trimmed := strings.TrimSpace(line.text)
		if trimmed == "" {
			index++
			continue
		}
		level := levelAt(index)
		if level > 0 {
			headings[level] = layout.headings[index].title
			for i := level + 1; i < len(headings); i++ {
				headings[i] = ""
			}
		}
		var section []string
		nearestHeading := ""
		for _, heading := range headings {
			if heading != "" {
				section = append(section, heading)
				nearestHeading = heading
			}
		}
		sectionRunes := []rune(strings.Join(section, " / "))
		if len(sectionRunes) > 256 {
			sectionRunes = sectionRunes[len(sectionRunes)-256:]
		}
		end := index + 1
		if heading, ok := layout.headings[index]; ok {
			end = heading.end + 1
		}
		quoted := strings.HasPrefix(trimmed, ">")
		fence := conversionFence(trimmed)
		structuredTable := fence != "" && fence[0] == ':'
		if fence != "" {
			quoted = fence[0] != ':'
			for end < len(lines) {
				candidate := strings.TrimSpace(lines[end].text)
				end++
				if strings.HasPrefix(candidate, fence) && strings.Trim(candidate, fence[:1]+" \t") == "" {
					break
				}
			}
		} else if qualifierEnd, ok := layout.listQualifiers[index]; ok && level == 0 {
			end = qualifierEnd + 1
		} else if level == 0 {
			list := isList(trimmed)
			table := tableAt(index)
			enumeration := list && conversionBareListItem.MatchString(trimmed)
			lead := false
			indent := len(line.text) - len(strings.TrimLeft(line.text, " \t"))
			for end < len(lines) {
				next := strings.TrimSpace(lines[end].text)
				if next == "" && end+1 < len(lines) {
					followingIndex := end + 1
					for followingIndex < len(lines)-1 && strings.TrimSpace(lines[followingIndex].text) == "" {
						followingIndex++
					}
					following := strings.TrimSpace(lines[followingIndex].text)
					bareList := conversionBareListItem.MatchString(following)
					if (strings.HasSuffix(strings.TrimSpace(lines[end-1].text), ":") || bareList) && (isList(following) || tableAt(followingIndex) || conversionFence(following) != "") {
						end = followingIndex
						next = following
						lead, list, table = true, isList(next), tableAt(end)
						enumeration = bareList
						if listEnd, ok := layout.listEnds[followingIndex]; ok {
							if qualifierEnd, found := layout.listQualifiers[followingIndex]; found {
								listEnd = max(listEnd, qualifierEnd)
							}
							end = listEnd + 1
							break
						}
						if marker := conversionFence(next); marker != "" {
							structuredTable = marker[0] == ':'
							end++
							for end < len(lines) {
								candidate := strings.TrimSpace(lines[end].text)
								end++
								if strings.HasPrefix(candidate, marker) && strings.Trim(candidate, marker[:1]+" \t") == "" {
									break
								}
							}
							break
						}
					} else if (table || enumeration) && following != "" && levelAt(end+1) == 0 && !isList(following) && !tableAt(end+1) && conversionFence(following) == "" {
						end++
						next, table, enumeration, list = following, false, false, false
					}
				}
				if next == "" || levelAt(end) > 0 || conversionFence(next) != "" {
					break
				}
				if table {
					if !tableAt(end) {
						table = false
					}
				} else if list {
					if tableAt(end) {
						break
					}
					nextIndent := len(lines[end].text) - len(strings.TrimLeft(lines[end].text, " \t"))
					if (!lead || enumeration) && isList(next) && nextIndent <= indent && !(enumeration && conversionBareListItem.MatchString(next)) && !(quoted && strings.HasPrefix(next, ">")) {
						break
					}
				} else if isList(next) || tableAt(end) {
					if !strings.HasSuffix(strings.TrimSpace(lines[end-1].text), ":") && !conversionBareListItem.MatchString(next) {
						break
					}
					lead = true
					list = isList(next)
					table = tableAt(end)
					enumeration = conversionBareListItem.MatchString(next)
					if listEnd, ok := layout.listEnds[end]; ok {
						if qualifierEnd, found := layout.listQualifiers[end]; found {
							listEnd = max(listEnd, qualifierEnd)
						}
						end = listEnd + 1
						break
					}
				}
				end++
			}
		}
		if structuredTable {
			next := end
			for next < len(lines) && strings.TrimSpace(lines[next].text) == "" {
				next++
			}
			paragraph := next
			for next < len(lines) && strings.TrimSpace(lines[next].text) != "" && levelAt(next) == 0 && !isList(lines[next].text) && !tableAt(next) && conversionFence(strings.TrimSpace(lines[next].text)) == "" {
				next++
			}
			if next > paragraph {
				end = next
			}
		}
		startOffset := line.offset
		endOffset := lines[end-1].offset + len(lines[end-1].text)
		raw := text[startOffset:endOffset]
		left := len(raw) - len(strings.TrimLeftFunc(raw, unicode.IsSpace))
		part := strings.TrimSpace(raw)
		id := "u-" + Digest([]byte(part))[:12]
		seen[id]++
		if seen[id] > 1 {
			id = fmt.Sprintf("%s-%d", id, seen[id])
		}
		unit := SourceUnit{ID: id, Line: line.number, Start: startOffset + left, End: startOffset + left + len(part), Text: part, Section: string(sectionRunes), Heading: nearestHeading, Quoted: quoted}
		for linkIndex < len(layout.links) && layout.links[linkIndex].offset < unit.End {
			link := layout.links[linkIndex]
			if link.offset >= unit.Start {
				unit.Links = append(unit.Links, link.SourceLink)
			}
			linkIndex++
		}
		for gapIndex < len(layout.gaps) && layout.gaps[gapIndex].offset < unit.End {
			gap := layout.gaps[gapIndex]
			if gap.offset >= unit.Start {
				unit.ContextIssue = gap.reason
			}
			gapIndex++
		}
		units = append(units, unit)
		index = end
	}
	return units
}

func conversionFence(line string) string {
	if strings.HasPrefix(line, ":::") && strings.TrimSpace(strings.TrimLeft(line, ":")) == "table" {
		return strings.Repeat(":", len(line)-len(strings.TrimLeft(line, ":")))
	}
	if !strings.HasPrefix(line, "\x60\x60\x60") && !strings.HasPrefix(line, "~~~") {
		return ""
	}
	marker := line[:1]
	return strings.Repeat(marker, len(line)-len(strings.TrimLeft(line, marker)))
}

func conversionDocumentContext(units []SourceUnit) string {
	var context strings.Builder
	seen := map[string]bool{}
	for index, unit := range units {
		if index >= 4 && !strings.HasPrefix(strings.TrimSpace(unit.Text), "#") {
			continue
		}
		if seen[unit.Text] || context.Len()+len(unit.Text)+1 > 4096 {
			continue
		}
		seen[unit.Text] = true
		context.WriteString(unit.Text)
		context.WriteByte('\n')
	}
	return context.String()
}

func planConversionBatches(units []SourceUnit) [][]SourceUnit {
	var batches [][]SourceUnit
	size := 0
	for _, unit := range units {
		unitBytes := conversionUnitBytes(unit)
		if len(batches) == 0 || (len(batches[len(batches)-1]) > 0 && (size+unitBytes > conversionBatchMaxBytes || len(batches[len(batches)-1]) >= conversionBatchMaxUnits)) {
			batches = append(batches, []SourceUnit{})
			size = 0
		}
		last := len(batches) - 1
		batches[last] = append(batches[last], unit)
		size += unitBytes
	}
	return batches
}

func conversionUnitBytes(unit SourceUnit) int {
	size := len(unit.Text) + len(unit.ContextIssue)
	for _, link := range unit.Links {
		size += len(link.Label) + len(link.Destination)
	}
	return size
}

func conversionPromptContext(units []SourceUnit) []map[string]any {
	context := make([]map[string]any, 0, len(units))
	for _, unit := range units {
		value := map[string]any{"text": unit.Text}
		if unit.Section != "" {
			value["section"] = unit.Section
		}
		if unit.Quoted {
			value["quoted"] = true
		}
		if len(unit.Links) > 0 {
			value["links"] = unit.Links
		}
		if unit.ContextIssue != "" {
			value["contextIssue"] = unit.ContextIssue
		}
		context = append(context, value)
	}
	return context
}

type boundedDiagnostics struct{ bytes.Buffer }

func (b *boundedDiagnostics) ReadFrom(reader io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{b}, reader)
}

func (b *boundedDiagnostics) Write(p []byte) (int, error) {
	n := len(p)
	if b.Len() < 32768 {
		left := 32768 - b.Len()
		if len(p) > left {
			p = p[:left]
		}
		_, _ = b.Buffer.Write(p)
	}
	return n, nil
}

func (b *boundedDiagnostics) category() string {
	text := strings.ToLower(b.String())
	if strings.Contains(text, "--safe-mode") && (strings.Contains(text, "unknown option") || strings.Contains(text, "unexpected argument")) {
		return "isolation_unsupported"
	}
	for _, category := range []struct {
		label string
		terms []string
	}{{"auth", []string{"unauthorized", "not signed in", "authentication"}}, {"permission", []string{"operation not permitted", "permission denied"}}, {"rate_limited", []string{"rate limit"}}, {"model_unavailable", []string{"model not found", "unsupported model", "model_not_found", "model_not_in_accessible_catalog"}}, {"stream_error", []string{"stream disconnected", "connection reset"}}} {
		for _, term := range category.terms {
			if strings.Contains(text, term) {
				return category.label
			}
		}
	}
	if regexp.MustCompile(`\b(?:http|status(?: code)?)[ :=]*401\b`).MatchString(text) {
		return "auth"
	}
	if regexp.MustCompile(`\b(?:http|status(?: code)?)[ :=]*429\b`).MatchString(text) {
		return "rate_limited"
	}
	return "process_error"
}

func safeConversionFailure(err error) string {
	for _, code := range []string{"invalid_json", "incomplete_accounting", "invalid_rules", "unproven_literals", "unattributed_rule", "inconsistent_outcome", "agent_unavailable", "agent_stalled", "agent_deadline", "agent_canceled", "agent_output_missing", "agent_output_limit", "agent_failed:auth", "agent_failed:permission", "agent_failed:rate_limited", "agent_failed:model_unavailable", "agent_failed:isolation_unsupported", "agent_failed:stream_error", "agent_failed:process_error"} {
		if err.Error() == code {
			return code
		}
	}
	return "invalid_response"
}
