package activitypub

import (
	"strings"
	"testing"

	"github.com/FChannel0/FChannel-Server/util"
)

func TestStandardContentToText(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "mitra answer with a mention of a local post",
			input: `<p><span class="h-card"><a class="u-url mention" href="http://fchan.example/fedi/VQ4D0BWC" rel="noopener">@fedi@fchan.example</a></span></p><p>супер, теперь и картинка долетела</p>`,
			want:  ">>http://fchan.example/fedi/VQ4D0BWC\n\nсупер, теперь и картинка долетела",
		},
		{
			name:  "mention of an actor stays a label",
			input: `<span class="h-card"><a class="u-url mention" href="http://fchan.example/fedi">@fedi@fchan.example</a></span>`,
			want:  "@fedi@fchan.example",
		},
		{
			name:  "line breaks and a plain link",
			input: `line1<br>line2<br/>see <a href="http://example.org/x">the docs</a>`,
			want:  "line1\nline2\nsee the docs (http://example.org/x)",
		},
		{
			name:  "link label equal to the target is not doubled",
			input: `<a href="http://example.org/x">http://example.org/x</a>`,
			want:  "http://example.org/x",
		},
		{
			name:  "escaped markup stays text",
			input: `<p>he said &lt;b&gt;bold&lt;/b&gt; &amp; left</p>`,
			want:  "he said <b>bold</b> & left",
		},
		{
			name:  "legacy plain text is untouched",
			input: "hello > there\r\nsecond line",
			want:  "hello > there\r\nsecond line",
		},
	} {
		got := StandardContentToText(tc.input)
		if got != tc.want {
			t.Fatalf("%s:\n got: %q\nwant: %q", tc.name, got, tc.want)
		}
	}
}

func TestStandardTextToHTML(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  string
	}{
		{"empty", "", ""},
		{"single line", "hello", "<p>hello</p>"},
		{"wrapped line", "a\nb", "<p>a<br />b</p>"},
		{"paragraphs", "a\n\nb", "<p>a</p><p>b</p>"},
		{"carriage returns", "a\r\nb", "<p>a<br />b</p>"},
		{"markup is passed through", "a <b>b</b>", "a <b>b</b>"},
		// Stored content is escaped when it is written, so the entities travel
		// to the peer as they are (escaping them again would show "&lt;").
		{"escaped text keeps its entities", "a & b &lt; c", "<p>a & b &lt; c</p>"},
		{"a stray angle bracket still gets wrapped", "a < b", "<p>a < b</p>"},
	} {
		got := StandardTextToHTML(tc.input)
		if got != tc.want {
			t.Fatalf("%s:\n got: %q\nwant: %q", tc.name, got, tc.want)
		}
	}
}

func TestContentRoundTripKeepsText(t *testing.T) {
	for _, text := range []string{"hello", "a\nb", "a\n\nb", "quote > here", ">>http://example.org/fedi/1"} {
		if got := StandardContentToText(StandardTextToHTML(text)); got != text {
			t.Fatalf("round trip of %q produced %q", text, got)
		}
	}
}

// Stored content is escaped by util.EscapeString on write (it turns "<" into
// "&lt;" and leaves the rest alone) and unescaped here on read, so a markup
// looking text survives the trip through the database as text even though the
// two conversions alone are not exact inverses.
func TestEscapedTextSurvivesTheDatabase(t *testing.T) {
	const stored = "he said &lt;b>bold&lt;/b> & left"

	text := StandardContentToText(StandardTextToHTML(stored))
	if text != "he said <b>bold</b> & left" {
		t.Fatalf("got %q", text)
	}

	if restored := StandardTextToHTML(util.EscapeString(text)); restored != "<p>"+stored+"</p>" {
		t.Fatalf("got %q", restored)
	}
}

// Inbound HTML must never carry executable markup or a scriptable URL into the
// text the board stores: a peer could otherwise smuggle a payload that survives
// to a template that re-wraps it. Every dangerous construct has to come out as
// inert plain text.
func TestStandardContentToTextNeutralizesXSS(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  string
	}{
		{"script removed with its payload", `<p>hi</p><script>alert(1)</script>`, "hi"},
		{"style removed", `<p>a</p><style>body{background:url(javascript:1)}</style>`, "a"},
		{"svg wrapper and inner script removed", `<svg><script>alert(1)</script></svg>ok`, "ok"},
		{"iframe removed", `<iframe src="http://evil.example"></iframe>text`, "text"},
		{"form removed with its fields", `x<form><input name="a"></form>`, "x"},
		{"javascript href keeps the label only", `<a href="javascript:alert(1)">click</a>`, "click"},
		{"javascript href with no label yields nothing", `<a href="javascript:alert(1)"></a>`, ""},
		{"data uri href is dropped", `<a href="data:text/html;base64,PHNjcmlwdD4=">x</a>`, "x"},
		{"vbscript href is dropped", `<a href="vbscript:msgbox">x</a>`, "x"},
	} {
		got := StandardContentToText(tc.input)
		if got != tc.want {
			t.Fatalf("%s:\n got: %q\nwant: %q", tc.name, got, tc.want)
		}

		for _, marker := range []string{"<", ">", "javascript:", "vbscript:", "data:", "<script"} {
			if strings.Contains(got, marker) {
				t.Fatalf("%s: result still carries %q: %q", tc.name, marker, got)
			}
		}
	}
}
