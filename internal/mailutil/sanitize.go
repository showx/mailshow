package mailutil

import (
	"bytes"
	"io"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var droppedTags = map[string]bool{
	"script":   true,
	"iframe":   true,
	"object":   true,
	"embed":    true,
	"link":     true,
	"meta":     true,
	"base":     true,
	"form":     true,
	"svg":      true,
	"math":     true,
	"frame":    true,
	"frameset": true,
	"applet":   true,
}

// SanitizeHTML 去掉脚本和危险链接，保留可在沙箱里阅读的排版。
func SanitizeHTML(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	nodes, err := html.ParseFragment(strings.NewReader(s), &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div})
	if err != nil {
		return ""
	}
	var buf bytes.Buffer
	for _, n := range nodes {
		if !keepNode(n) {
			continue
		}
		cleanNode(n)
		_ = html.Render(&buf, n)
	}
	return buf.String()
}

func keepNode(n *html.Node) bool {
	if n.Type == html.CommentNode {
		return false
	}
	if n.Type == html.ElementNode && droppedTags[n.Data] {
		return false
	}
	return true
}

func cleanNode(n *html.Node) {
	if n.Type == html.ElementNode {
		n.Attr = filterAttrs(n.Attr)
		if n.Data == "a" {
			n.Attr = append(n.Attr,
				html.Attribute{Key: "rel", Val: "noopener noreferrer"},
				html.Attribute{Key: "target", Val: "_blank"},
			)
		}
		if n.Data == "style" {
			var b strings.Builder
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == html.TextNode {
					b.WriteString(c.Data)
				}
			}
			n.FirstChild = nil
			n.LastChild = nil
			if cleaned := cleanCSS(b.String()); cleaned != "" {
				n.AppendChild(&html.Node{Type: html.TextNode, Data: cleaned})
			}
		}
	}
	var next *html.Node
	for c := n.FirstChild; c != nil; c = next {
		next = c.NextSibling
		if !keepNode(c) {
			n.RemoveChild(c)
			continue
		}
		cleanNode(c)
	}
}

func filterAttrs(attrs []html.Attribute) []html.Attribute {
	out := make([]html.Attribute, 0, len(attrs))
	for _, attr := range attrs {
		key := strings.ToLower(attr.Key)
		if strings.HasPrefix(key, "on") || key == "srcdoc" || key == "formaction" || key == "srcset" {
			continue
		}
		switch key {
		case "href", "src", "poster", "action", "background", "cite":
			safe, ok := safeURL(attr.Val)
			if !ok {
				continue
			}
			attr.Val = safe
		case "style":
			cleaned := cleanCSS(attr.Val)
			if cleaned == "" {
				continue
			}
			attr.Val = cleaned
		}
		out = append(out, attr)
	}
	return out
}

func safeURL(raw string) (string, bool) {
	u := strings.TrimSpace(raw)
	l := strings.ToLower(strings.TrimSpace(u))
	l = strings.ReplaceAll(l, "\t", "")
	l = strings.ReplaceAll(l, "\n", "")
	l = strings.ReplaceAll(l, "\r", "")
	switch {
	case strings.HasPrefix(l, "https://"), strings.HasPrefix(l, "http://"), strings.HasPrefix(l, "mailto:"):
		return u, true
	case strings.HasPrefix(l, "data:image/"):
		if strings.Contains(l, "script") {
			return "", false
		}
		return u, true
	case strings.HasPrefix(u, "#") && !strings.ContainsAny(u, "\r\n"):
		return u, true
	default:
		return "", false
	}
}

func cleanCSS(s string) string {
	lower := strings.ToLower(s)
	if strings.Contains(lower, "@import") || strings.Contains(lower, "expression(") || strings.Contains(lower, "javascript:") || strings.Contains(lower, "behavior:") {
		return ""
	}
	return s
}

// stringsNewReader 单独放在这里，避免 html 文本抽取和标准库导入缠在一起。
func stringsNewReader(s string) io.Reader {
	return strings.NewReader(s)
}
