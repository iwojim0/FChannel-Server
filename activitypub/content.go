package activitypub

import (
	"html"
	"regexp"
	"strings"
)

// FChannel stores post content as plain text with its own lightweight markup
// (">>" quotes, spoilers, code blocks) and escapes "<" on every path that
// renders it. Standard implementations send HTML, which the board used to print
// literally, and their readers expect HTML back, so both directions need a
// translation between the two dialects.

var (
	// crossLink is the IRI shape FChannel itself quotes: host plus at least two
	// path segments. An actor or board IRI (one segment) is not a quotable post.
	crossLink = regexp.MustCompile(`^https?://[^/\s]+/[^/\s]+/\S*$`)

	// anchorBlock is non-greedy so consecutive mentions do not merge into one
	// block. Attribute values are entity-escaped by every serializer in the fediverse.
	anchorBlock = regexp.MustCompile(`(?is)<a\b[^>]*>.*?</a>`)
	hrefAttr    = regexp.MustCompile(`(?i)href="([^"]*)"`)
	classAttr   = regexp.MustCompile(`(?i)class="([^"]*)"`)

	lineBreak = regexp.MustCompile(`(?is)<br\s*/?>`)
	paraBreak = regexp.MustCompile(`(?is)</p>|</div>|</li>|</blockquote>|</h[1-6]>`)
	tags      = regexp.MustCompile(`(?s)<[^>]*>`)

	blankLines = regexp.MustCompile(`(\r\n|\r|\n){3,}`)
)

// StandardContentToText turns the HTML a Mastodon/Mitra note carries into the
// plain-text form this codebase stores. Mention links that address a quotable
// post become ">>IRI" so the board renders them as its own cross-links; every
// other anchor keeps its label with the target beside it. Documents without any
// markup (legacy FChannel posts) are returned untouched.
func StandardContentToText(content string) string {
	if content == "" || !strings.Contains(content, "<") {
		return content
	}

	content = anchorBlock.ReplaceAllStringFunc(content, func(anchor string) string {
		href := html.UnescapeString(firstSubmatch(hrefAttr, anchor))
		label := strings.TrimSpace(tags.ReplaceAllString(anchorInner(anchor), ""))

		if isMention(classAttr.FindString(anchor)) {
			// A mention of a quotable post becomes FChannel's own cross-link; a
			// mention of an actor keeps its acct label, which already says who
			// is addressed.
			if crossLink.MatchString(href) {
				return ">>" + href
			}

			if label != "" {
				return label
			}

			return href
		}

		if label == "" || label == href {
			return href
		}

		return label + " (" + href + ")"
	})

	content = lineBreak.ReplaceAllString(content, "\n")
	content = paraBreak.ReplaceAllString(content, "\n\n")
	content = tags.ReplaceAllString(content, "")

	// Entities are decoded only after the tags are gone, so markup that a peer
	// escaped as text stays text.
	content = html.UnescapeString(content)
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")
	content = blankLines.ReplaceAllString(content, "\n\n")

	return strings.TrimSpace(content)
}

// StandardTextToHTML wraps FChannel's plain-text content in the paragraphs and
// line breaks Mastodon and Mitra render. Stored content is already escaped on
// write (util.EscapeString), so it is embedded as it is; documents that already
// carry markup are returned untouched.
func StandardTextToHTML(content string) string {
	if content == "" || tags.MatchString(content) {
		return content
	}

	text := strings.ReplaceAll(content, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")

	paragraphs := strings.Split(text, "\n\n")

	for i, paragraph := range paragraphs {
		paragraphs[i] = "<p>" + strings.ReplaceAll(paragraph, "\n", "<br />") + "</p>"
	}

	return strings.Join(paragraphs, "")
}

// anchorInner returns the markup between an anchor's opening and closing tag.
func anchorInner(anchor string) string {
	open := strings.Index(anchor, ">")
	closing := strings.LastIndex(anchor, "<")

	if open < 0 || closing < 0 || closing <= open {
		return ""
	}

	return anchor[open+1 : closing]
}

func firstSubmatch(re *regexp.Regexp, value string) string {
	groups := re.FindStringSubmatch(value)
	if len(groups) < 2 {
		return ""
	}

	return groups[1]
}

// isMention reports whether an anchor's class property marks it as a Fediverse
// mention (Mastodon and Mitra use "u-url mention" inside an h-card span).
func isMention(classProperty string) bool {
	if classProperty == "" {
		return false
	}

	for _, class := range strings.Fields(firstSubmatch(classAttr, classProperty)) {
		if class == "mention" {
			return true
		}
	}

	return false
}
