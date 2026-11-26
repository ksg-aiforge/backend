package parser

import (
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/html"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

const imageHost = "img.softline.com"

// blockText returns the text of a node keeping the line structure of block elements.
func blockText(root *html.Node) string {
	var builder strings.Builder

	writeBlockText(&builder, root)

	lines := strings.Split(builder.String(), "\n")
	result := make([]string, 0, len(lines))

	for _, line := range lines {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			result = append(result, line)
		}
	}

	return strings.Join(result, "\n")
}

func writeBlockText(builder *strings.Builder, node *html.Node) {
	if node.Type == html.TextNode {
		builder.WriteString(node.Data)
	}

	if node.Type == html.ElementNode {
		switch node.Data {
		case "script", "style":
			return
		case "br":
			builder.WriteString("\n")
		case "p", "div", "li", "ul", "ol", "tr", "h1", "h2", "h3", "h4", "h5", "h6", "table":
			builder.WriteString("\n")
			defer builder.WriteString("\n")
		}
	}

	for child := node.FirstChild; child != nil; child = child.NextSibling {
		writeBlockText(builder, child)
	}
}

type galleryImage struct {
	url  string
	area int64
}

// images collects the product gallery. The same picture appears several times (thumbnails, the card, the
// zoom popup), so pictures are grouped by the image id in the path and the largest variant of each is kept;
// <source> tags (avif/webp duplicates) are ignored.
func images(root *html.Node) []string {
	var order []string

	best := map[string]galleryImage{}

	for list := range source.Elements(root, "ul") {
		if !source.HasClass(list, "b-hardware-gallery__list") {
			continue
		}

		for img := range source.Elements(list, "img") {
			id, candidate, ok := galleryCandidate(source.Attr(img, "src"))
			if !ok {
				continue
			}

			current, seen := best[id]
			if !seen {
				order = append(order, id)
			}

			if !seen || candidate.area > current.area {
				best[id] = candidate
			}
		}
	}

	result := make([]string, 0, len(order))
	for _, id := range order {
		result = append(result, best[id].url)
	}

	return result
}

// galleryCandidate parses https://img.softline.com/mcf/<hash>/<image id>/<mode>-<opts>-<W>x<H>.<ext>;
// the original ("origin", 0x0) counts as the largest.
func galleryCandidate(src string) (string, galleryImage, bool) {
	src = strings.TrimSpace(src)
	if strings.HasPrefix(src, "//") {
		src = "https:" + src // A scheme-relative address.
	}

	parsed, err := url.Parse(src)
	if err != nil || parsed.Host != imageHost {
		return "", galleryImage{}, false
	}

	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) != 4 || parts[0] != "mcf" {
		return "", galleryImage{}, false
	}

	name := parts[3]
	if dot := strings.LastIndex(name, "."); dot >= 0 {
		name = name[:dot]
	}

	area := int64(0)
	if strings.HasPrefix(name, "origin") {
		area = 1 << 40
	} else if dash := strings.LastIndex(name, "-"); dash >= 0 {
		area = sizeArea(name[dash+1:])
	}

	return parts[2], galleryImage{url: parsed.String(), area: area}, true
}

func sizeArea(size string) int64 {
	width, height, found := strings.Cut(size, "x")
	if !found {
		return 0
	}

	w, errW := strconv.ParseInt(width, 10, 64)
	h, errH := strconv.ParseInt(height, 10, 64)

	if errW != nil || errH != nil {
		return 0
	}

	return w * h
}
