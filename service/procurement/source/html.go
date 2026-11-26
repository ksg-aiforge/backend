package source

import (
	"bytes"
	"fmt"
	"iter"
	"strings"

	"golang.org/x/net/html"
)

func ParseHTML(data []byte) (*html.Node, error) {
	root, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("parsing marketplace HTML: %w", err)
	}

	return root, nil
}

func Elements(root *html.Node, tag string) iter.Seq[*html.Node] {
	return func(yield func(*html.Node) bool) {
		visitElements(root, tag, yield)
	}
}

func visitElements(node *html.Node, tag string, yield func(*html.Node) bool) bool {
	if node.Type == html.ElementNode && (tag == "" || node.Data == tag) && !yield(node) {
		return false
	}

	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if !visitElements(child, tag, yield) {
			return false
		}
	}

	return true
}

func Attr(node *html.Node, name string) string {
	for _, attribute := range node.Attr {
		if attribute.Key == name {
			return attribute.Val
		}
	}

	return ""
}

func NodeText(node *html.Node) string {
	var result strings.Builder
	writeNodeText(&result, node)
	return result.String()
}

func writeNodeText(result *strings.Builder, node *html.Node) {
	if node.Type == html.TextNode {
		result.WriteString(node.Data)
	}

	for child := node.FirstChild; child != nil; child = child.NextSibling {
		writeNodeText(result, child)
	}
}

func HasClass(node *html.Node, class string) bool {
	for _, token := range strings.Fields(Attr(node, "class")) {
		if token == class {
			return true
		}
	}

	return false
}

func Text(node *html.Node) string {
	if node == nil {
		return ""
	}

	return strings.Join(strings.Fields(NodeText(node)), " ")
}

func FirstClass(root *html.Node, class string) *html.Node {
	for node := range Elements(root, "") {
		if HasClass(node, class) {
			return node
		}
	}

	return nil
}
