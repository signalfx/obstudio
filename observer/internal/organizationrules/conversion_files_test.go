package organizationrules

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
)

func testWordDocument(t *testing.T, body string) []byte {
	t.Helper()
	var data bytes.Buffer
	archive := zip.NewWriter(&data)
	part, err := archive.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(part, `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>%s</w:body></w:document>`, body); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func testPDFDocument(content string) []byte {
	return testPDFPage(content, "")
}

func testPDFPage(content, annotation string) []byte {
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(content), content),
	}
	if annotation != "" {
		objects[2] = strings.TrimSuffix(objects[2], ">>") + "/Annots [" + annotation + "] >>"
	}
	var output strings.Builder
	output.WriteString("%PDF-1.4\n")
	var offsets []int
	for i, object := range objects {
		offsets = append(offsets, output.Len())
		fmt.Fprintf(&output, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	start := output.Len()
	fmt.Fprintf(&output, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&output, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&output, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, start)
	return []byte(output.String())
}

func TestConversionDocumentFilesPreserveStructure(t *testing.T) {
	word := testWordDocument(t, `
	<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Required telemetry</w:t></w:r></w:p>
	<w:p><w:r><w:t>Every HTTP route must emit the metric below.</w:t></w:r></w:p>
	<w:tbl>
	 <w:tr><w:trPr><w:tblHeader/></w:trPr>
	  <w:tc><w:p><w:r><w:t>Metric name</w:t></w:r></w:p></w:tc>
	  <w:tc><w:p><w:r><w:t>Data type</w:t></w:r></w:p></w:tc>
	  <w:tc><w:p><w:r><w:t>Unit</w:t></w:r></w:p></w:tc></w:tr>
	 <w:tr><w:tc><w:p><w:r><w:t>http.server.request.duration</w:t></w:r></w:p></w:tc>
	  <w:tc><w:p><w:r><w:t>Histogram</w:t></w:r></w:p></w:tc>
	  <w:tc><w:p><w:r><w:t>s</w:t></w:r></w:p></w:tc></w:tr>
	</w:tbl>
	<w:p><w:pPr><w:numPr><w:ilvl w:val="0"/><w:numId w:val="1"/></w:numPr></w:pPr><w:r><w:t>Keep request logs private.</w:t></w:r></w:p>
	<w:p><w:pPr><w:numPr><w:ilvl w:val="1"/><w:numId w:val="1"/></w:numPr></w:pPr><w:r><w:t>Omit Authorization header values.</w:t></w:r></w:p>`)
	pdf := testPDFDocument(`BT /F1 12 Tf
	1 0 0 1 72 740 Tm (Required telemetry) Tj
	1 0 0 1 72 704 Tm (Every HTTP route must emit the metric below.) Tj
	1 0 0 1 72 668 Tm (Metric name) Tj 1 0 0 1 290 668 Tm (Data type) Tj 1 0 0 1 380 668 Tm (Unit) Tj
	1 0 0 1 72 645 Tm (http.server.request.duration) Tj 1 0 0 1 290 645 Tm (Histogram) Tj 1 0 0 1 380 645 Tm (s) Tj
	1 0 0 1 72 608 Tm (\225) Tj 1 0 0 1 90 608 Tm (Keep request logs private.) Tj
	ET
`)
	for _, test := range []struct {
		format string
		data   []byte
		extras []string
	}{
		{"docx", word, []string{"# Required telemetry", "  - Omit Authorization header values."}},
		{"PDF", pdf, []string{"## Page 1"}},
	} {
		t.Run(test.format, func(t *testing.T) {
			source, err := prepareDocumentFile(context.Background(), SourceDocument{
				Name: "policy", Format: test.format, Data: test.data,
			})
			if err != nil {
				t.Fatal(err)
			}
			if source.Format != "md" || len(source.Issues) != 0 || source.Data != nil {
				t.Fatalf("expected readable prepared text, got %+v", source)
			}
			for _, want := range append([]string{
				"Every HTTP route must emit the metric below.",
				"| Metric name | Data type | Unit |",
				"| http.server.request.duration | Histogram | s |",
				"- Keep request logs private.",
			}, test.extras...) {
				if !strings.Contains(source.Content, want) {
					t.Errorf("missing %q from %s", want, source.Content)
				}
			}
			var rows []conversionMetricRow
			for _, unit := range conversionUnits(source.Content) {
				rows = append(rows, unit.MetricRows...)
			}
			if len(rows) != 1 || rows[0].Name != "http.server.request.duration" || rows[0].DataType != "histogram" || rows[0].Unit != "s" {
				t.Fatalf("typed metric evidence changed during import: %+v", rows)
			}
		})
	}
}

func TestConversionPDFKeepsWrappedCellsWithTheirRow(t *testing.T) {
	file := testPDFDocument(`BT /F1 12 Tf
	1 0 0 1 72 726 Tm (The following table describes application logging.) Tj
	1 0 0 1 72 700 Tm (Category) Tj 1 0 0 1 220 700 Tm (Requirement) Tj
	1 0 0 1 72 678 Tm (Application logs) Tj 1 0 0 1 220 678 Tm (Store all service records) Tj
	1 0 0 1 220 664 Tm (for the required retention period.) Tj
	1 0 0 1 72 628 Tm (Protect log storage.) Tj
	ET
`)
	content, issues, err := readPDFDocument(context.Background(), file)
	if err != nil || len(issues) != 0 {
		t.Fatalf("PDF layout was incomplete: %v %v", issues, err)
	}
	for _, want := range []string{
		"Cell 2:\nStore all service records\nfor the required retention period.",
		":::\n\n\nProtect log storage.",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("missing %q in %s", want, content)
		}
	}
}

func TestConversionPDFPreservesNumberedRequirements(t *testing.T) {
	file := testPDFDocument(`BT /F1 12 Tf
	1 0 0 1 72 720 Tm (7.) Tj 1 0 0 1 92 720 Tm (Record request duration.) Tj
	1 0 0 1 72 700 Tm (12\)) Tj 1 0 0 1 96 700 Tm (Apply the exception to requirement 7.) Tj
	ET
`)
	content, issues, err := readPDFDocument(context.Background(), file)
	if err != nil || len(issues) != 0 {
		t.Fatalf("could not read PDF requirements: %+v, %v", issues, err)
	}
	var normalized strings.Builder
	for _, unit := range conversionUnits(content) {
		normalized.WriteString(unit.Text + "\n")
	}
	for _, want := range []string{"7. Record request duration.", "12) Apply the exception to requirement 7."} {
		if !strings.Contains(normalized.String(), want) {
			t.Errorf("missing %q from normalized requirements: %s", want, normalized.String())
		}
	}
}

func TestConversionPDFDetectsMixedScansWithoutBlockingSearchablePages(t *testing.T) {
	const title = "BT /F1 12 Tf 1 0 0 1 72 744 Tm (Logging requirements) Tj ET\n"
	const bodyImage = "q 500 0 0 580 35 70 cm BI /W 1 /H 1 /CS /G /BPC 8 ID \xff\nEI Q\n"
	const logoImage = "q 35 0 0 35 35 700 cm BI /W 1 /H 1 /CS /G /BPC 8 ID \xff\nEI Q\n"
	const textLayer = `BT /F1 12 Tf
	1 0 0 1 72 595 Tm (Every application must export trace spans to the collector.) Tj
	1 0 0 1 72 420 Tm (Every request has a stable route attribute.) Tj
	1 0 0 1 72 255 Tm (Do not record authorization headers.) Tj
	ET
`
	for _, test := range []struct {
		name, document string
		warn           bool
	}{
		{"header with scanned body", title + bodyImage, true},
		{"scanned body with searchable text layer", title + bodyImage + textLayer, false},
		{"selectable policy with a small logo", title + logoImage + textLayer, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := SourceDocument{Name: "policy.pdf", Format: "pdf", Data: testPDFDocument(test.document)}
			result, err := Convert(context.Background(), "codex", source, func(context.Context, string, string) ([]byte, error) {
				return []byte(`{"kind":"reference","reason":"Classification control","evidence":["Logging requirements"]}`), nil
			})
			if err != nil || !strings.Contains(result.Original, "Logging requirements") {
				t.Fatalf("selectable text was lost: %+v, %v", result, err)
			}
			if test.warn {
				if result.Coverage.Completeness != "partial" || len(result.Issues) == 0 ||
					result.Issues[0].Source != "PDF page 1" || !strings.Contains(result.Issues[0].Reason, "without enough selectable text") {
					t.Fatalf("unread image did not keep the draft incomplete: %+v", result)
				}
			} else if result.Coverage.Completeness != "accounted" {
				t.Fatalf("searchable policy was incorrectly marked incomplete: %+v", result.Issues)
			}
		})
	}
}

func TestConversionWordKeepsWrappedRowsAndCells(t *testing.T) {
	data := testWordDocument(t, `
	<w:tbl><w:tblPr/><w:tblGrid/>
	 <w:sdt><w:sdtContent><w:tr><w:trPr/>
	  <w:sdt><w:sdtContent><w:tc><w:p><w:r><w:t>Log <![CDATA[retention]]> policy</w:t></w:r></w:p></w:tc></w:sdtContent></w:sdt>
	  <w:tc><w:p><w:r><w:t>Keep seven days.</w:t></w:r></w:p></w:tc>
	 </w:tr></w:sdtContent></w:sdt>
	</w:tbl>`)
	content, issues, err := readWordDocument(context.Background(), data)
	if err != nil || len(issues) != 0 || !strings.Contains(content, "| Log retention policy | Keep seven days. |") {
		t.Fatalf("Word table requirements were not preserved: %q, %+v, %v", content, issues, err)
	}
}

func TestConversionDocumentFilesReportUnreadableContent(t *testing.T) {
	scanned := testPDFDocument("q 500 0 0 700 20 20 cm BI /W 1 /H 1 /CS /G /BPC 8 ID \xff\nEI Q\n")
	cases := []struct {
		name   string
		format string
		data   []byte
		want   string
	}{
		{"scan", "pdf", scanned, "needs OCR"},
		{"image in Word", "docx", testWordDocument(t, "<w:p><w:r><w:drawing/></w:r></w:p>"), "Embedded Word content"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			result, err := Convert(context.Background(), "codex", SourceDocument{Name: test.name, Format: test.format, Data: test.data}, func(context.Context, string, string) ([]byte, error) {
				t.Fatal("unreadable input reached the coding agent")
				return nil, nil
			})
			if err != nil || result.YAML != "" || result.Coverage.Completeness != "partial" ||
				len(result.Issues) == 0 || !strings.Contains(result.Issues[0].Reason, test.want) {
				t.Fatalf("expected an unfinished draft with %q, got %+v, %v", test.want, result, err)
			}
		})
	}
	for _, format := range []string{"pdf", "docx", "doc", "md"} {
		if _, err := prepareDocumentFile(context.Background(), SourceDocument{Format: format, Data: []byte("Not a document")}); err == nil {
			t.Errorf("accepted arbitrary bytes as %s", format)
		}
	}
}

func TestConversionPDFKeepsExternalLinkEvidence(t *testing.T) {
	content, issues, err := readPDFDocument(context.Background(), testPDFPage(
		"BT /F1 12 Tf 1 0 0 1 72 720 Tm (Follow) Tj 1 0 0 1 110 720 Tm (the telemetry policy) Tj ET\n",
		"<< /Type /Annot /Subtype /Link /Rect [110 716 240 735] /A << /S /URI /URI (https://example.com/telemetry) >> >>",
	))
	if err != nil || len(issues) != 0 {
		t.Fatalf("could not extract linked PDF text: %+v, %v", issues, err)
	}
	for _, unit := range conversionUnits(content) {
		for _, link := range unit.Links {
			if link.Label == "the telemetry policy" && link.Destination == "https://example.com/telemetry" {
				return
			}
		}
	}
	t.Fatalf("link evidence was lost: %s", content)
}

func TestConversionPDFReportsTextlessAndAmbiguousLayout(t *testing.T) {
	for _, test := range []struct {
		name, content, warning string
	}{
		{"outlined content", "72 700 m 80 720 l 88 700 l h f\n", "No selectable text was found"},
		{"aligned prose columns", `BT /F1 12 Tf
1 0 0 1 72 720 Tm (Public endpoints require) Tj 1 0 0 1 340 720 Tm (Internal endpoints require) Tj
1 0 0 1 72 706 Tm (only the required service name.) Tj 1 0 0 1 340 706 Tm (only the required trace ID.) Tj
1 0 0 1 340 692 Tm (Use explicit trace sampling.) Tj
ET
`, "could not be interpreted reliably"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, issues, err := readPDFDocument(context.Background(), testPDFDocument(test.content))
			if err != nil || len(issues) != 1 || issues[0].Source != "PDF page 1" ||
				!strings.Contains(issues[0].Reason, test.warning) {
				t.Fatalf("expected page-level warning %q, got %+v, %v", test.warning, issues, err)
			}
		})
	}
}

func TestConversionWordFlagsOmittedNumbering(t *testing.T) {
	const w = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	var data bytes.Buffer
	archive := zip.NewWriter(&data)
	for name, content := range map[string]string{
		"document": `<w:document xmlns:w="` + w + `"><w:body>
<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Required telemetry</w:t></w:r></w:p>
<w:p><w:pPr><w:numPr><w:numId w:val="2"/></w:numPr></w:pPr><w:r><w:t>Record request duration.</w:t></w:r></w:p>
<w:p><w:pPr><w:numPr><w:numId w:val="3"/></w:numPr></w:pPr><w:r><w:t>Set the service name.</w:t></w:r></w:p>
</w:body></w:document>`,
		"styles": `<w:styles xmlns:w="` + w + `"><w:style w:styleId="Heading1"><w:pPr><w:numPr><w:numId w:val="1"/></w:numPr></w:pPr></w:style></w:styles>`,
		"numbering": `<w:numbering xmlns:w="` + w + `">
<w:abstractNum w:abstractNumId="1"><w:lvl w:ilvl="0"><w:numFmt w:val="decimal"/></w:lvl></w:abstractNum>
<w:abstractNum w:abstractNumId="2"><w:lvl w:ilvl="0"><w:numFmt w:val="bullet"/></w:lvl></w:abstractNum>
<w:num w:numId="1"><w:abstractNumId w:val="1"/></w:num>
<w:num w:numId="2"><w:abstractNumId w:val="2"/></w:num>
<w:num w:numId="3"><w:abstractNumId w:val="2"/><w:lvlOverride w:ilvl="0"><w:lvl w:ilvl="0"><w:numFmt w:val="decimal"/></w:lvl></w:lvlOverride></w:num>
</w:numbering>`,
	} {
		entry, err := archive.Create("word/" + name + ".xml")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	content, issues, err := readWordDocument(context.Background(), data.Bytes())
	if err != nil || len(issues) != 2 || issues[0].Source != "Word body block 1" ||
		issues[1].Source != "Word body block 3" || !strings.Contains(issues[0].Reason, "automatic numbering") {
		t.Fatalf("expected numbered heading and list override to require review: %+v, %v", issues, err)
	}
	if !strings.Contains(content, "# Required telemetry") || !strings.Contains(content, "- Record request duration.") {
		t.Fatalf("heading or bullet lost: %s", content)
	}
}

func TestConversionPDFKeepsTitleOutOfMetricTableLead(t *testing.T) {
	const lead = "Every HTTP route must emit the metric in the table below for the success test case."
	file := testPDFDocument(`BT /F1 18 Tf
1 0 0 1 72 734 Tm (Application telemetry standard) Tj
/F1 10 Tf
1 0 0 1 72 711 Tm (` + lead + `) Tj
1 0 0 1 72 688 Tm (Metric name) Tj 1 0 0 1 285 688 Tm (Type) Tj 1 0 0 1 375 688 Tm (Unit) Tj
1 0 0 1 72 666 Tm (http.server.request.duration) Tj 1 0 0 1 285 666 Tm (Histogram) Tj 1 0 0 1 375 666 Tm (s) Tj
ET
`)
	content, issues, err := readPDFDocument(context.Background(), file)
	if err != nil || len(issues) != 0 {
		t.Fatalf("could not read metric policy: %+v, %v", issues, err)
	}
	for _, unit := range conversionUnits(content) {
		if len(unit.MetricRows) == 1 {
			if !strings.HasPrefix(unit.Text, lead+"\n") || strings.Contains(unit.Text, "Application telemetry standard") {
				t.Fatalf("metric table has the wrong governing text: %q", unit.Text)
			}
			return
		}
	}
	t.Fatalf("metric row missing: %s", content)
}
