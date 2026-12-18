package api

import (
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestPublishableArtifactMIME(t *testing.T) {
	cases := []struct {
		mime     string
		name     string
		wantMIME string
		wantOK   bool
	}{
		{"text/html", "index.html", "text/html", true},
		{"text/html; charset=utf-8", "report", "text/html", true},
		{"text/markdown", "notes.md", "text/markdown", true},
		{"text/x-markdown", "README.MD", "text/markdown", true},
		{"text/plain", "notes.markdown", "text/markdown", true},
		{"application/octet-stream", "page.htm", "text/html", true},
		{"image/png", "photo.png", "", false},
		{"image/png", "sneaky.html", "", false},
		{"application/pdf", "doc.pdf", "", false},
	}
	for _, tc := range cases {
		got, ok := db.PublishableArtifactMIME(tc.mime, tc.name)
		if ok != tc.wantOK || got != tc.wantMIME {
			t.Errorf("PublishableArtifactMIME(%q, %q) = (%q, %v), want (%q, %v)", tc.mime, tc.name, got, ok, tc.wantMIME, tc.wantOK)
		}
	}
}

func TestPublicArtifactsOrigin(t *testing.T) {
	t.Setenv("MISTY_ENVIRONMENT", "development")
	t.Setenv("MISTY_PUBLIC_API_URL", "https://api.misty.test")

	t.Setenv("MISTY_PUBLIC_ARTIFACTS_ORIGIN", "")
	if _, _, ok := publicArtifactsOrigin(); ok {
		t.Fatal("expected unset origin to be invalid")
	}

	t.Setenv("MISTY_PUBLIC_ARTIFACTS_ORIGIN", "https://artifacts.misty.test/")
	origin, host, ok := publicArtifactsOrigin()
	if !ok || origin != "https://artifacts.misty.test" || host != "artifacts.misty.test" {
		t.Fatalf("got (%q, %q, %v), want (https://artifacts.misty.test, artifacts.misty.test, true)", origin, host, ok)
	}

	t.Setenv("MISTY_PUBLIC_ARTIFACTS_ORIGIN", "https://api.misty.test")
	if _, _, ok := publicArtifactsOrigin(); ok {
		t.Fatal("expected same origin as API to be rejected")
	}

	t.Setenv("MISTY_PUBLIC_ARTIFACTS_ORIGIN", "https://artifacts.misty.test/extra")
	if _, _, ok := publicArtifactsOrigin(); ok {
		t.Fatal("expected origin with path to be rejected")
	}

	t.Setenv("MISTY_ENVIRONMENT", "production")
	t.Setenv("MISTY_PUBLIC_ARTIFACTS_ORIGIN", "http://artifacts.misty.test")
	if _, _, ok := publicArtifactsOrigin(); ok {
		t.Fatal("expected http origin in production to be rejected")
	}
}

func TestRenderPublishedMarkdownHTML(t *testing.T) {
	raw := []byte("# Title <script>alert(1)</script>\n\nHello **world** and *italics* with `<code>`.\n\n- [Safe](https://example.com/a)\n- [Bad](javascript:alert(1))\n\n```\n<b>raw</b>\n```\n")
	out := string(renderPublishedMarkdownHTML("Doc <tag>", raw))
	if strings.Contains(out, "<script>") {
		t.Fatalf("raw script tag was not escaped: %s", out)
	}
	if strings.Contains(out, `href="javascript:`) {
		t.Fatalf("javascript: link was rendered as href: %s", out)
	}
	for _, want := range []string{
		"<title>Doc &lt;tag&gt;</title>",
		"<h1>Title &lt;script&gt;alert(1)&lt;/script&gt;</h1>",
		"<strong>world</strong>",
		"<em>italics</em>",
		"<code>&lt;code&gt;</code>",
		`<a href="https://example.com/a" rel="noopener noreferrer">Safe</a>`,
		"<pre><code>&lt;b&gt;raw&lt;/b&gt;\n</code></pre>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing expected output %q in:\n%s", want, out)
		}
	}
}
