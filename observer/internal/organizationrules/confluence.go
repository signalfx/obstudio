package organizationrules

import (
	"errors"
	"golang.org/x/net/html"
	"io"
	"net/url"
	"strings"
)

func confluenceStorageHTML(content string) (string, error) {
	if !strings.Contains(content, "<ac:") && !strings.Contains(content, "<ri:") && !strings.Contains(content, "<time") && !strings.Contains(content, "<![CDATA[") {
		return content, nil
	}
	var out strings.Builder
	var literals []string
	remaining, offset := content, 0
	tokenizer := html.NewTokenizer(strings.NewReader(remaining))
	for {
		kind := tokenizer.Next()
		raw := string(tokenizer.Raw())
		// HTML treats XML CDATA as a comment, potentially ending at the first '>'.
		// Read through the actual CDATA terminator before resuming tokenization.
		if (kind == html.CommentToken || kind == html.ErrorToken) && strings.HasPrefix(raw, "<![CDATA[") {
			end := strings.Index(remaining[offset+9:], "]]>")
			if end < 0 {
				return "", errors.New("Confluence literal content is missing its CDATA terminator")
			}
			out.WriteString(html.EscapeString(remaining[offset+9 : offset+9+end]))
			remaining = remaining[offset+9+end+3:]
			offset = 0
			tokenizer = html.NewTokenizer(strings.NewReader(remaining))
			continue
		}
		if kind == html.ErrorToken {
			if tokenizer.Err() != io.EOF {
				return "", errors.New("Confluence content could not be read")
			}
			if len(literals) > 0 {
				return "", errors.New("Confluence literal content is missing its closing tag")
			}
			return out.String(), nil
		}
		offset += len(raw)
		if kind == html.StartTagToken || kind == html.EndTagToken || kind == html.SelfClosingTagToken {
			token := tokenizer.Token()
			literal := token.Data == "ac:plain-text-body" || token.Data == "ac:plain-text-link-body"
			if literal && kind == html.StartTagToken {
				literals = append(literals, token.Data)
			}
			if literal && kind == html.EndTagToken {
				if len(literals) == 0 || literals[len(literals)-1] != token.Data {
					return "", errors.New("Confluence literal content has mismatched closing tags")
				}
				literals = literals[:len(literals)-1]
			}
			if kind == html.SelfClosingTagToken && !strings.Contains(" area base br col embed hr img input link meta param source track wbr ", " "+token.Data+" ") {
				raw = strings.TrimSuffix(raw, "/>") + ">" + "</" + token.Data + ">"
			}
		}
		out.WriteString(raw)
	}
}

func confluenceAttribute(node *html.Node, name string) string {
	for _, attribute := range node.Attr {
		if attribute.Key == name {
			return attribute.Val
		}
	}
	return ""
}

func confluenceReference(node *html.Node) string {
	if node.Type != html.ElementNode || !strings.HasPrefix(node.Data, "ri:") {
		return ""
	}
	switch node.Data {
	case "ri:page", "ri:blog-post":
		title := confluenceAttribute(node, "ri:content-title")
		id := confluenceAttribute(node, "ri:content-id")
		if title == "" {
			title, id = id, ""
		}
		if title != "" {
			if space := confluenceAttribute(node, "ri:space-key"); space != "" {
				title += " (" + space + ")"
			}
			if id != "" {
				title += " [" + id + "]"
			}
			return title
		}
	case "ri:url":
		if name := confluenceAttribute(node, "ri:value"); name != "" {
			if parsed, err := url.Parse(name); err == nil {
				parsed.User = nil
				return parsed.String()
			}
			return name
		}
	case "ri:attachment":
		// Signed query strings can occur in image attachment metadata. Only the
		// readable filename belongs in the model's source text and diagnostics.
		name, _, _ := strings.Cut(confluenceAttribute(node, "ri:filename"), "?")
		name, _, _ = strings.Cut(name, "#")
		if parsed, err := url.Parse(name); err == nil && parsed.Host != "" {
			parsed.User = nil
			name = parsed.String()
		}
		if name != "" {
			if owner := confluenceElement(node, "ri:page", 0); owner != nil {
				name += " on " + confluenceReference(owner)
			}
			return name
		}
	case "ri:user":
		for _, attribute := range []string{"ri:account-id", "ri:userkey", "ri:username"} {
			if name := confluenceAttribute(node, attribute); name != "" {
				return name
			}
		}
	case "ri:space":
		if name := confluenceAttribute(node, "ri:space-key"); name != "" {
			return name
		}
	case "ri:content-entity":
		if name := confluenceAttribute(node, "ri:content-id"); name != "" {
			return name
		}
	}
	return node.Data
}

func confluenceReadableReference(node *html.Node) bool {
	name := strings.TrimSpace(confluenceReference(node))
	if name == "" || name == node.Data {
		return false
	}
	switch node.Data {
	case "ri:page", "ri:blog-post", "ri:url", "ri:user", "ri:space", "ri:content-entity":
		return true
	case "ri:attachment":
		for parent, depth := node.Parent, 0; parent != nil && depth < maxDocumentDepth; parent, depth = parent.Parent, depth+1 {
			if parent.Data == "ac:image" {
				return false
			}
			if parent.Data == "ac:link" {
				return true
			}
		}
	}
	return false
}

func confluenceMacroName(node *html.Node) string {
	for _, attribute := range node.Attr {
		if attribute.Key == "ac:name" {
			return attribute.Val
		}
	}
	return ""
}

func confluenceElement(node *html.Node, name string, depth int) *html.Node {
	if depth > maxDocumentDepth {
		return nil
	}
	if node.Type == html.ElementNode && node.Data == name {
		return node
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if found := confluenceElement(child, name, depth+1); found != nil {
			return found
		}
	}
	return nil
}

func confluenceFormattingNode(node *html.Node, depth int) bool {
	if node.Type != html.ElementNode {
		return false
	}
	switch node.Data {
	case "ac:parameter":
		return confluenceMacroName(node) != "title"
	case "ac:adf-attribute", "ac:task-id", "ac:task-status":
		return true
	case "ac:adf-fallback":
		if node.Parent != nil {
			found, complete := confluenceADFContentState(node.Parent, depth)
			return found && complete
		}
		return false
	case "ac:structured-macro":
		return confluenceMacroName(node) == "toc"
	}
	return false
}

func confluenceReadableText(node *html.Node, depth int) bool {
	if depth > maxDocumentDepth {
		return false
	}
	if node.Type == html.TextNode {
		return strings.TrimSpace(node.Data) != ""
	}
	switch node.Data {
	case "script", "style", "iframe", "ac:adf-attribute", "ac:task-id", "ac:task-status":
		return false
	case "ac:parameter":
		if confluenceMacroName(node) != "title" {
			return false
		}
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if confluenceReadableText(child, depth+1) {
			return true
		}
	}
	return false
}

func confluenceADFContentState(node *html.Node, depth int) (bool, bool) {
	found, complete := false, true
	var inspect func(*html.Node, int)
	inspect = func(child *html.Node, depth int) {
		if depth > maxDocumentDepth {
			complete = false
			return
		}
		if child.Data == "ac:adf-fallback" {
			return
		}
		if child.Data == "ac:adf-content" {
			found = true
			complete = complete && confluenceReadableText(child, depth+1)
			return
		}
		for c := child.FirstChild; c != nil; c = c.NextSibling {
			inspect(c, depth+1)
		}
	}
	inspect(node, depth)
	return found, complete
}

func confluenceContentIssues(content, format string) []ConversionIssue {
	issues := []ConversionIssue{}
	if format != "html" {
		return issues
	}
	normalized, err := confluenceStorageHTML(content)
	if err != nil {
		return []ConversionIssue{{Kind: "unreadable", Source: "Confluence document", Reason: err.Error()}}
	}
	doc, err := html.Parse(strings.NewReader(normalized))
	if err != nil {
		return issues
	}
	var walk func(*html.Node, int)
	walk = func(node *html.Node, depth int) {
		if depth > maxDocumentDepth || len(issues) >= 1000 {
			return
		}
		if node.Type == html.ElementNode {
			unread := node.Data == "ac:image" || (strings.HasPrefix(node.Data, "ri:") && !confluenceReadableReference(node))
			for _, attr := range node.Attr {
				if attr.Key == "data-type" && attr.Val == "media" {
					unread = true
				}
				if attr.Key == "data-type" && attr.Val == "extension" {
					macro := ""
					for _, field := range node.Attr {
						if field.Key == "data-extension-key" {
							macro = field.Val
						}
					}
					switch macro {
					case "toc", "code", "noformat", "info", "note", "warning", "tip", "panel", "expand", "status":
					default:
						unread = true
					}
				}
			}
			if node.Data == "ac:adf-extension" {
				found, complete := confluenceADFContentState(node, depth)
				fallback := confluenceElement(node, "ac:adf-fallback", depth)
				unread = ((found && !complete) || !confluenceReadableText(node, depth)) && (fallback == nil || !confluenceReadableText(fallback, depth))
			}
			if node.Data == "ac:structured-macro" {
				switch confluenceMacroName(node) {
				case "toc", "code", "noformat", "info", "note", "warning", "tip", "panel", "expand", "status":
				default:
					unread = true
				}
			}
			if unread {
				source := "Confluence " + node.Data
				if name := confluenceReference(node); name != "" {
					source += ": " + name
				}
				issues = append(issues, ConversionIssue{Kind: "unreadable", Source: source, Reason: "Linked or embedded content was not loaded; import its requirements as text before treating this document as complete"})
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child, depth+1)
		}
	}
	walk(doc, 0)
	return issues
}
