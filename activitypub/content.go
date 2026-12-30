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

	// quoteRef finds FChannel's ">>IRI" quote syntax so outbound standard
	// notes can expose those references as AS2 Link objects (FEP-e232).
	quoteRef = regexp.MustCompile(`>>` + "(https?://[^<>\\s]+)")

	// anchorBlock is non-greedy so consecutive mentions do not merge into one
	// block. Attribute values are entity-escaped by every serializer in the fediverse.
	anchorBlock = regexp.MustCompile(`(?is)<a\b[^>]*>.*?</a>`)
	hrefAttr    = regexp.MustCompile(`(?i)href="([^"]*)"`)
	classAttr   = regexp.MustCompile(`(?i)class="([^"]*)"`)

	lineBreak = regexp.MustCompile(`(?is)<br\s*/?>`)
	paraBreak = regexp.MustCompile(`(?is)</p>|</div>|</li>|</blockquote>|</h[1-6]>`)
	tags      = regexp.MustCompile(`(?s)<[^>]*>`)

	blankLines = regexp.MustCompile(`(\r\n|\r|\n){3,}`)

	// safeDisplayURL guards an href we are about to embed into stored text.
	// Only linkable schemes are kept; javascript:, data:, vbscript:, file:,
	// blob: and friends are dropped with their target so a mention/link from a
	// peer cannot smuggle an executable URL into content that a template later
	// turns back into an anchor.
	safeDisplayURL = regexp.MustCompile(`(?i)^(https?:|mailto:)`)

	// dangerousPatterns strip raw-text/embedded containers whose *contents*
	// must be discarded too: a plain tag strip would leave the payload of a
	// "<script>alert(1)</script>" or "<svg><script>..." behind as loose text,
	// which can resurface as markup once a peer or template re-wraps it. RE2
	// has no backreference, so one open/close pattern is compiled per element.
	dangerousPatterns = compileDangerousPatterns()
)

// dangerousElements lists the elements whose whole block (tags plus inner
// payload) is removed from a peer's HTML content.
var dangerousElements = []string{
	"script", "style", "iframe", "frame", "frameset", "object", "embed",
	"form", "input", "button", "textarea", "select", "noscript", "template",
	"svg", "math", "xmp", "title",
}

func compileDangerousPatterns() []*regexp.Regexp {
	patterns := make([]*regexp.Regexp, 0, len(dangerousElements))

	for _, name := range dangerousElements {
		patterns = append(patterns, regexp.MustCompile(`(?is)<`+name+`\b.*?</`+name+`\s*>`))
	}

	return patterns
}

// removeDangerousElements deletes every dangerous element together with its
// contents, so a peer cannot smuggle a live payload past the plain tag strip.
func removeDangerousElements(content string) string {
	for _, pattern := range dangerousPatterns {
		content = pattern.ReplaceAllString(content, "")
	}

	return content
}

// isSafeDisplayURL reports whether a peer-supplied URL may be kept in stored
// content. Relative/empty hrefs are not kept as URLs; anything that is not a
// plain http/https/mailto target is rejected.
func isSafeDisplayURL(href string) bool {
	href = strings.TrimSpace(href)
	if href == "" {
		return false
	}

	return safeDisplayURL.MatchString(href)
}

// StandardContentToText turns the HTML a Mastodon/Mitra note carries into the
// plain-text form this codebase stores. Mention links that address a quotable
// post become ">>IRI" so the board renders them as its own cross-links; every
// other anchor keeps its label with the target beside it. Documents without any
// markup (legacy FChannel posts) are returned untouched.
func StandardContentToText(content string) string {
	if content == "" || !strings.Contains(content, "<") {
		return content
	}

	// Drop dangerous containers (with their payload) before anything else, so
	// their contents can never survive as loose text or be picked up as an
	// anchor target below.
	content = removeDangerousElements(content)

	content = anchorBlock.ReplaceAllStringFunc(content, func(anchor string) string {
		href := html.UnescapeString(firstSubmatch(hrefAttr, anchor))
		label := strings.TrimSpace(tags.ReplaceAllString(anchorInner(anchor), ""))
		keepHref := isSafeDisplayURL(href)

		if isMention(classAttr.FindString(anchor)) {
			// A mention of a quotable post becomes FChannel's own cross-link; a
			// mention of an actor keeps its acct label, which already says who
			// is addressed. crossLink only matches http/https, so a dangerous
			// scheme can never take the ">>" form.
			if crossLink.MatchString(href) {
				return ">>" + href
			}

			if label != "" {
				return label
			}

			if keepHref {
				return href
			}

			return ""
		}

		if label == "" || label == href {
			if keepHref {
				return href
			}

			return label
		}

		if keepHref {
			return label + " (" + href + ")"
		}

		return label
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

// MentionTag builds the anonymous AS2 object Mastodon/Mitra-style servers expect
// in object.tag when a post addresses a remote actor.
func MentionTag(actorID string) ObjectBase {
	return ObjectBase{
		Type: "Mention",
		Href: actorID,
		Name: MentionName(actorID),
	}
}

// AddMentionTag records a Mention tag when obj will be delivered to actorID.
func AddMentionTag(obj ObjectBase, actorID string) ObjectBase {
	if !mentionableActorID(actorID) || hasMentionTag(obj, actorID) {
		return obj
	}

	obj.Tag = append(obj.Tag, MentionTag(actorID))

	return obj
}

// MentionName derives an acct-like label from an actor IRI. It never performs
// network work; if a preferredUsername was already resolved it is used,
// otherwise the handle is read from the IRI shape itself.
func MentionName(actorID string) string {
	if actorID == "" {
		return ""
	}

	actor, instance := GetActorAndInstance(actorID)

	if actor != "" && instance != "" {
		key := actor + "@" + instance
		if cached, ok := ActorCache[key]; ok && cached.PreferredUsername != "" {
			return "@" + cached.PreferredUsername + "@" + instance
		}

		return "@" + actor + "@" + instance
	}

	return actorID
}

func hasMentionTag(obj ObjectBase, actorID string) bool {
	for _, tag := range obj.Tag {
		if tag.Type == "Mention" && tag.Href == actorID {
			return true
		}
	}

	return false
}
