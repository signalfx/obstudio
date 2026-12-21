package organizationrules

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

func prepareDocumentFile(ctx context.Context, source SourceDocument) (SourceDocument, error) {
	format := strings.ToLower(source.Format)
	if format == "doc" {
		return source, errors.New("save the Word document as .docx and upload it again")
	}
	if format != "pdf" && format != "docx" {
		if len(source.Data) != 0 {
			return source, errors.New("binary uploads must be PDF or Word (.docx)")
		}
		return source, nil
	}
	if len(source.Data) == 0 || len(source.Data) > MaxDocumentBytes || source.Content != "" {
		return source, errors.New("provide a nonempty PDF or Word file up to 1 MiB")
	}
	var content string
	var issues []ConversionIssue
	var err error
	if format == "pdf" {
		content, issues, err = readPDFDocument(ctx, source.Data)
	} else {
		content, issues, err = readWordDocument(ctx, source.Data)
	}
	if err != nil {
		return source, err
	}
	source.Format, source.Content, source.Data = "md", content, nil
	source.Issues = append(source.Issues, issues...)
	return source, nil
}

func documentLinkURL(target string) string {
	link, err := url.Parse(target)
	if err != nil || strings.ContainsAny(link.String(), "<>\\\n\r\t ") {
		return ""
	}
	web := (link.Scheme == "https" || link.Scheme == "http") && link.Host != "" && link.User == nil
	if web || (link.Scheme == "mailto" && link.Opaque != "") {
		return link.String()
	}
	return ""
}

func documentLink(label, target string) string {
	label = strings.NewReplacer("\\", "\\\\", "[", "\\[", "]", "\\]").Replace(label)
	return "[" + label + "](<" + target + ">)"
}
