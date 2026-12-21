package core

import (
	"mime"
	"regexp"
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"
)

var eventAttr = regexp.MustCompile(`\son[a-z]+\s*=`)

func TestSanitizeHTMLBypasses(t *testing.T) {
	bad := []string{
		`<script>alert(1)</script>`,
		`<scr<script></script>ipt>alert(1)</script>`,
		`<img/src=x/onerror=alert(1)>`,
		`<a href="jav&#x61;script:alert(1)">x</a>`,
		`<a href="javascript&colon;alert(1)">x</a>`,
		`<a href=" java\tscript:alert(1)">x</a>`,
		`<svg/onload=alert(1)>`,
		`<svg><a xlink:href="javascript:alert(1)">x</a></svg>`,
		`<iframe src="https://evil.test"></iframe>`,
		`<math><mi xlink:href="javascript:alert(1)">x</mi></math>`,
		`<div style="background:url(javascript:alert(1))">x</div>`,
		`<img src="data:image/svg+xml;base64,PHN2Zz4=">`,
		`<form action="https://evil.test"><input name=a></form>`,
		`<base href="https://evil.test/">`,
		`<meta http-equiv="refresh" content="0;url=https://evil.test">`,
		`<!--<script>alert(1)</script>-->`,
		`<style>@import "https://evil.test/x.css";</style>`,
	}
	for _, in := range bad {
		out := strings.ToLower(sanitizeHTML(in))
		if eventAttr.MatchString(out) {
			t.Errorf("sanitizeHTML(%q) = %q keeps an event handler", in, out)
		}
		for _, needle := range []string{"<script", "javascript", "<svg", "<iframe", "<form", "<input", "<base", "<meta", "<style", "url(", "image/svg", "xlink"} {
			if strings.Contains(out, needle) {
				t.Errorf("sanitizeHTML(%q) = %q still contains %q", in, out, needle)
			}
		}
	}
	good := map[string]string{
		`<p>Hello <b>there</b></p>`:                                       `<p>Hello <b>there</b></p>`,
		`<a href="https://example.com/a?b=1&amp;c=2">link</a>`:            `<a href="https://example.com/a?b=1&amp;c=2">link</a>`,
		`<img src="cid:logo@x" alt="logo">`:                               `<img src="cid:logo@x" alt="logo">`,
		`<p dir="rtl">مرحبا</p>`:                                          `<p dir="rtl">مرحبا</p>`,
		`<table border="0"><tr><td style="color:red">1</td></tr></table>`: `<table border="0"><tr><td style="color:red">1</td></tr></table>`,
		`a < b & c`: `a &lt; b &amp; c`,
	}
	for in, want := range good {
		if got := sanitizeHTML(in); got != want {
			t.Errorf("sanitizeHTML(%q) = %q, want %q", in, got, want)
		}
	}
}

func FuzzSanitizeHTML(f *testing.F) {
	f.Add(`<p>hi</p><script>x</script><a href="javascript:1">`)
	f.Add(`<img src=x onerror=1><svg onload=1>`)
	f.Add(`<scr<script></script>ipt>jAvAsCript:`)
	f.Fuzz(func(t *testing.T, in string) {
		out := sanitizeHTML(in)
		// Whatever a browser makes of the output, it may only contain allowed
		// tags with allowed, inert attributes.
		z := xhtml.NewTokenizer(strings.NewReader(out))
		for {
			tt := z.Next()
			if tt == xhtml.ErrorToken {
				return
			}
			if tt != xhtml.StartTagToken && tt != xhtml.SelfClosingTagToken {
				continue
			}
			tok := z.Token()
			if !allowedTags[tok.Data] {
				t.Fatalf("%q -> %q has tag %q", in, out, tok.Data)
			}
			for _, a := range tok.Attr {
				if !allowedAttrs[a.Key] || (urlAttrs[a.Key] && !safeURL(a.Val, a.Key == "src")) {
					t.Fatalf("%q -> %q has attribute %s=%q", in, out, a.Key, a.Val)
				}
			}
		}
	})
}

func TestFoldHeader(t *testing.T) {
	subj := strings.Repeat("مرحبا بكم في الدعم ", 14) + "[#1042]"
	out := foldHeader(subj)
	for _, line := range strings.Split(out, "\r\n") {
		if len(line) > 78 {
			t.Fatalf("line too long (%d): %q", len(line), line)
		}
	}
	dec := new(mime.WordDecoder)
	got, err := dec.DecodeHeader(strings.ReplaceAll(out, "\r\n", ""))
	if err != nil || got != subj {
		t.Fatalf("round trip: %v %q", err, got)
	}
	if foldHeader("Plain subject [#1]") != "Plain subject [#1]" {
		t.Fatal("ASCII subjects stay as they are")
	}
}
