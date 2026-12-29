package page

import (
	"encoding/base64"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kovetskiy/mark/v16/confluence"
	"github.com/stretchr/testify/assert"
)

func TestParseLinks(t *testing.T) {
	markdown := `
	[example1](../path/to/example.md#second-heading)
	[example2](../path/to/example.md)
	[example3](#heading-in-document)
	[Text link that should be put as attachment](../path/to/example.txt)
	[Image link that should be put as attachment](../path/to/example.png)
	[relative link without dots](relative-link-without-dots.md)
	[relative link without dots but with hash](relative-link-without-dots-but-with-hash.md#hash)
	[example [example]](example.md)
	`

	links := parseLinks(markdown)

	assert.Equal(t, "../path/to/example.md#second-heading", links[0].full)
	assert.Equal(t, "../path/to/example.md", links[0].filename)
	assert.Equal(t, "second-heading", links[0].hash)

	assert.Equal(t, "../path/to/example.md", links[1].full)
	assert.Equal(t, "../path/to/example.md", links[1].filename)
	assert.Equal(t, "", links[1].hash)

	assert.Equal(t, "#heading-in-document", links[2].full)
	assert.Equal(t, "", links[2].filename)
	assert.Equal(t, "heading-in-document", links[2].hash)

	assert.Equal(t, "../path/to/example.txt", links[3].full)
	assert.Equal(t, "../path/to/example.txt", links[3].filename)
	assert.Equal(t, "", links[3].hash)

	assert.Equal(t, "../path/to/example.png", links[4].full)
	assert.Equal(t, "../path/to/example.png", links[4].filename)
	assert.Equal(t, "", links[4].hash)

	assert.Equal(t, "relative-link-without-dots.md", links[5].full)
	assert.Equal(t, "relative-link-without-dots.md", links[5].filename)
	assert.Equal(t, "", links[5].hash)

	assert.Equal(t, "relative-link-without-dots-but-with-hash.md#hash", links[6].full)
	assert.Equal(t, "relative-link-without-dots-but-with-hash.md", links[6].filename)
	assert.Equal(t, "hash", links[6].hash)

	assert.Equal(t, "example.md", links[7].full)
	assert.Equal(t, len(links), 8)
}

func TestEncodeTinyLinkID(t *testing.T) {
	// Test cases for the tiny link encoding algorithm.
	// The algorithm: little-endian bytes -> base64 -> URL-safe transform
	tests := []struct {
		name     string
		pageID   uint64
		expected string
	}{
		{
			name:     "small page ID",
			pageID:   98319,
			expected: "D4AB",
		},
		{
			name:     "another small page ID",
			pageID:   98320,
			expected: "EIAB",
		},
		{
			name:     "large page ID (Confluence Cloud)",
			pageID:   5000000001,
			expected: "AfIFKgE",
		},
		{
			name:     "page ID 1",
			pageID:   1,
			expected: "AQ",
		},
		{
			name:     "page ID 255",
			pageID:   255,
			expected: "-w",
		},
		{
			name:     "page ID 256",
			pageID:   256,
			expected: "AAE",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := encodeTinyLinkID(tt.pageID)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestGenerateTinyLink(t *testing.T) {
	tests := []struct {
		name     string
		baseURL  string
		pageID   string
		expected string
		wantErr  bool
	}{
		{
			name:     "cloud URL with trailing slash",
			baseURL:  "https://example.atlassian.net/wiki/",
			pageID:   "5000000001",
			expected: "https://example.atlassian.net/wiki/x/AfIFKgE",
			wantErr:  false,
		},
		{
			name:     "cloud URL without trailing slash",
			baseURL:  "https://example.atlassian.net/wiki",
			pageID:   "5000000001",
			expected: "https://example.atlassian.net/wiki/x/AfIFKgE",
			wantErr:  false,
		},
		{
			name:     "server URL",
			baseURL:  "https://confluence.example.com",
			pageID:   "98319",
			expected: "https://confluence.example.com/x/D4AB",
			wantErr:  false,
		},
		{
			name:     "invalid page ID",
			baseURL:  "https://example.atlassian.net/wiki",
			pageID:   "not-a-number",
			expected: "",
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := GenerateTinyLink(tt.baseURL, tt.pageID)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expected, result)
			}
		})
	}
}

// encodeTinyLinkIDPerl32 implements the Perl algorithm from Atlassian docs
// using pack("L", $pageID) which is 32-bit little-endian.
// This is used to validate our implementation matches the documented algorithm.
func encodeTinyLinkIDPerl32(id uint32) string {
	buf := make([]byte, 4)
	binary.LittleEndian.PutUint32(buf, id)
	encoded := base64.StdEncoding.EncodeToString(buf)

	var result strings.Builder
	for _, c := range encoded {
		switch c {
		case '=':
			continue
		case '/':
			result.WriteByte('-')
		case '+':
			result.WriteByte('_')
		default:
			result.WriteRune(c)
		}
	}
	s := result.String()
	// Perl strips trailing 'A' chars (which are base64 for zero bits)
	s = strings.TrimRight(s, "A")
	return s
}

func TestEncodeTinyLinkIDMatchesPerl(t *testing.T) {
	// Validate that our implementation matches the Perl algorithm from:
	// https://support.atlassian.com/confluence/kb/how-to-programmatically-generate-the-tiny-link-of-a-confluence-page
	testIDs := []uint32{1, 255, 256, 65535, 98319, 98320}

	for _, id := range testIDs {
		goResult := encodeTinyLinkID(uint64(id))
		perlResult := encodeTinyLinkIDPerl32(id)
		assert.Equal(t, perlResult, goResult, "ID %d should match Perl implementation", id)
	}
}

func TestEncodeTinyLinkIDLargeIDs(t *testing.T) {
	// Test large page IDs (> 32-bit) which are common in Confluence Cloud
	// These exceed Perl's pack("L") but our implementation handles them
	largeID := uint64(5000000001)
	result := encodeTinyLinkID(largeID)
	assert.NotEmpty(t, result)
	assert.Equal(t, "AfIFKgE", result)

	// Verify the result is a valid URL-safe base64-like string
	assert.Regexp(t, `^[A-Za-z0-9_-]+$`, result)
}

type fakeConfluence struct {
	server   *httptest.Server
	requests []string
}

func newFakeConfluence(t *testing.T, body string) (*fakeConfluence, *confluence.API) {
	t.Helper()
	f := &fakeConfluence{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests = append(f.requests, r.URL.Path+"?"+r.URL.RawQuery)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(f.server.Close)
	return f, confluence.NewAPI(f.server.URL, "user", "pass", false)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	assert.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	assert.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

const pageIDDoc = "<!-- PageID: 98319 -->\n\n# Page\n"

func TestParseLinksMultiple(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"same line", "[a](a.md) and [b](b.md)", []string{"a.md", "b.md"}},
		{"table row", "| [a](a.md) | [b](b.md) |", []string{"a.md", "b.md"}},
		{"adjacent", "[a](a.md)[b](b.md)", []string{"a.md", "b.md"}},
		{"image skipped", "![i](i.png) [a](a.md)", []string{"a.md"}},
		{"image only", "![i](i.png)", []string{}},
		{"percent encoded", "[x](../Dir%20Name/Page.md)", []string{"../Dir%20Name/Page.md"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := []string{}
			for _, l := range parseLinks(tt.in) {
				got = append(got, l.full)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestResolveRelativeLinksPageID(t *testing.T) {
	tests := []struct {
		name     string
		file     string
		link     string
		wantTo   string
		wantFrom string
	}{
		{"encoded dir and file", "Dir Name/Page.md", "[x](../Dir%20Name/Page.md)", "/x/D4AB", "../Dir%20Name/Page.md"},
		{"literal percent in name", "Dir%20Name/Page.md", "[x](../Dir%20Name/Page.md)", "/x/D4AB", "../Dir%20Name/Page.md"},
		{"encoded file with fragment", "Page Name.md", "[x](../Page%20Name.md#section)", "/x/D4AB#section", "../Page%20Name.md#section"},
		{"explicit page in HTML", "page.html", "[x](../page.html)", "/x/D4AB", "../page.html"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, filepath.Join(root, tt.file), pageIDDoc)
			base := filepath.Join(root, "src")
			assert.NoError(t, os.MkdirAll(base, 0o755))
			f, api := newFakeConfluence(t, `{}`)

			links, err := ResolveRelativeLinks(api, nil, []byte(tt.link), base, "", false, false, nil, false, "doc.md", true)
			assert.NoError(t, err)
			if assert.Len(t, links, 1) {
				assert.Equal(t, tt.wantFrom, links[0].From)
				assert.Equal(t, f.server.URL+tt.wantTo, links[0].To)
			}
			assert.Empty(t, f.requests)
		})
	}
}

func TestResolveRelativeLinksTwoOnOneLine(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.md"), pageIDDoc)
	writeFile(t, filepath.Join(root, "b.md"), pageIDDoc)
	_, api := newFakeConfluence(t, `{}`)

	for _, md := range []string{"[a](a.md) and [b](b.md)", "| [a](a.md) | [b](b.md) |", "[a](a.md)[b](b.md)"} {
		links, err := ResolveRelativeLinks(api, nil, []byte(md), root, "", false, false, nil, false, "doc.md", true)
		assert.NoError(t, err)
		assert.Len(t, links, 2, md)
	}
}

func TestResolveRelativeLinksNoTitleNoAPICall(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "notes.txt"), "just some text\n")
	f, api := newFakeConfluence(t, `{"results":[{"id":"123"}],"_links":{"base":"http://x/wiki"}}`)

	links, err := ResolveRelativeLinks(api, nil, []byte("[n](notes.txt)"), root, "SPACE", true, false, nil, false, "doc.md", true)
	assert.NoError(t, err)
	assert.Empty(t, links)
	assert.Empty(t, f.requests)
}

func TestResolveRelativeLinksMissingMarkdown(t *testing.T) {
	root := t.TempDir()
	_, api := newFakeConfluence(t, `{}`)
	md := []byte("[x](missing.md)")

	links, err := ResolveRelativeLinks(api, nil, md, root, "", false, false, nil, false, "doc.md", false)
	assert.NoError(t, err)
	assert.Empty(t, links)

	links, err = ResolveRelativeLinks(api, nil, md, root, "", false, false, nil, false, "doc.md", true)
	assert.Empty(t, links)
	if assert.Error(t, err) {
		assert.Contains(t, err.Error(), "missing.md")
		assert.Contains(t, err.Error(), "file not found")
	}

	_, reason, err := resolveLink(api, root, markdownLink{full: "missing.md", filename: "missing.md"}, "", false, false, nil, false)
	assert.NoError(t, err)
	assert.Contains(t, reason, "file not found")
}

func TestResolveRelativeLinksIgnoredTargets(t *testing.T) {
	root := t.TempDir()
	f, api := newFakeConfluence(t, `{}`)
	md := "![alt](img.png)\n[x](https://example.com/a.md)\n[m](mailto:a@example.com)\n[h](#anchor)\n[p](//example.com/a.md)\n"

	links, err := ResolveRelativeLinks(api, nil, []byte(md), root, "", false, false, nil, false, "doc.md", true)
	assert.NoError(t, err)
	assert.Len(t, links, 1) // only the same-page anchor, unchanged as before
	assert.Equal(t, "#anchor", links[0].From)
	assert.Empty(t, f.requests)
}

func TestResolveRelativeLinksNonMarkdownSilent(t *testing.T) {
	root := t.TempDir()
	assert.NoError(t, os.Mkdir(filepath.Join(root, "dir"), 0o755))
	_, api := newFakeConfluence(t, `{}`)

	links, err := ResolveRelativeLinks(api, nil, []byte("[a](nope.txt) [b](dir) [c](nope.html)"), root, "", false, false, nil, false, "doc.md", true)
	assert.NoError(t, err)
	assert.Empty(t, links)
}

func TestResolveRelativeLinksSkipNonMarkdown(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "dir", "index.html"), "<style>body { color: #f4f5f7; }</style>\n")
	writeFile(t, filepath.Join(root, "notes.txt"), "# Notes\n")
	writeFile(t, filepath.Join(root, "data.json"), `{"name":"example"}`)
	writeFile(t, filepath.Join(root, "extra.txt"), "<!-- Space: DOC -->\n\n# Notes\n")
	md := []byte("[x](dir/index.html)")

	for _, tt := range []struct {
		name                 string
		fromH1, fromFilename bool
	}{
		{"no inference", false, false},
		{"heading", true, false},
		{"filename", false, true},
		{"both", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, api := newFakeConfluence(t, `{"results":[{"id":"98319"}],"_links":{"base":"http://wiki.example/wiki"}}`)
			links, err := ResolveRelativeLinks(api, nil, md, root, "DOC", tt.fromH1, tt.fromFilename, nil, false, "doc.md", true)
			assert.NoError(t, err)
			assert.Empty(t, links)
			assert.Empty(t, f.requests)

			for _, target := range []string{"notes.txt", "data.json", "extra.txt"} {
				resolved, reason, err := resolveLink(api, root, markdownLink{filename: target}, "DOC", tt.fromH1, tt.fromFilename, nil, true)
				assert.NoError(t, err)
				assert.Empty(t, resolved)
				assert.Empty(t, reason)
			}
			assert.Empty(t, f.requests)
		})
	}
}

func TestResolveRelativeLinksExplicitTitleAndMarkdown(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "page.html"), "<!-- Space: DOC -->\r\n<!-- Title: Explicit -->\r\n\r\n# Ignore\r\n")
	writeFile(t, filepath.Join(root, "id.html"), "<!-- PageID: 98319 -->")
	writeFile(t, filepath.Join(root, "Page.MARKDOWN"), "# Inferred\n")
	f, api := newFakeConfluence(t, `{"results":[{"id":"98319"}],"_links":{"base":"http://wiki.example/wiki"}}`)

	links, err := ResolveRelativeLinks(api, nil, []byte("[a](page.html) [b](Page%2EMARKDOWN) [c](id.html)"), root, "DOC", true, true, nil, false, "doc.md", true)
	assert.NoError(t, err)
	if assert.Len(t, links, 3) {
		assert.Equal(t, f.server.URL+"/x/D4AB", links[2].To)
	}
	if assert.Len(t, f.requests, 2) {
		assert.Contains(t, f.requests[0], "title=Explicit")
		assert.Contains(t, f.requests[1], "title=Inferred")
	}
}

func TestResolveRelativeLinksTitleLookup(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "t.md"), "<!-- Space: DOC -->\n<!-- Title: Target -->\n\nbody\n")

	t.Run("found", func(t *testing.T) {
		f, api := newFakeConfluence(t, `{"results":[{"id":"98319"}],"_links":{"base":"http://wiki.example/wiki"}}`)
		links, err := ResolveRelativeLinks(api, nil, []byte("[t](t.md)"), root, "", false, false, nil, false, "doc.md", true)
		assert.NoError(t, err)
		if assert.Len(t, links, 1) {
			assert.Equal(t, "http://wiki.example/wiki/x/D4AB", links[0].To)
		}
		if assert.NotEmpty(t, f.requests) {
			assert.Contains(t, f.requests[0], "title=Target")
		}
	})

	t.Run("not found", func(t *testing.T) {
		_, api := newFakeConfluence(t, `{"results":[],"_links":{"base":""}}`)
		links, err := ResolveRelativeLinks(api, nil, []byte("[t](t.md)"), root, "", false, false, nil, false, "doc.md", false)
		assert.NoError(t, err)
		assert.Empty(t, links)

		_, reason, err := resolveLink(api, root, markdownLink{full: "t.md", filename: "t.md"}, "", false, false, nil, false)
		assert.NoError(t, err)
		assert.Contains(t, reason, "page not found in Confluence")
		assert.Contains(t, reason, "Target")

		_, err = ResolveRelativeLinks(api, nil, []byte("[t](t.md)"), root, "", false, false, nil, false, "doc.md", true)
		assert.Error(t, err)
	})
}

func TestParseLinksText(t *testing.T) {
	tests := []struct {
		name     string
		markdown string
		expected []string
	}{
		{"two levels of nested brackets", `[a [b [c]]](x.md)`, []string{"x.md"}},
		{"nested brackets with trailing text", `[a [b [c] d] e](x.md)`, []string{"x.md"}},
		{"escaped bracket in text", `[a\]b](x.md)`, []string{"x.md"}},
		{"image inside link", `[![i](i.png)](p.md)`, []string{"p.md"}},
		{"text wrapped over one line break", "[a\nb](x.md)", []string{"x.md"}},
		{"text never spans a blank line", "[a\n\nb](x.md)", nil},
		{"stray bracket before a later paragraph", "see [note\n\n  \nthen ](x.md) and [b](y.md)", []string{"y.md"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, link := range parseLinks(tt.markdown) {
				got = append(got, link.full)
			}
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestResolveRelativeLinksRepeatedTarget(t *testing.T) {
	dir := t.TempDir()

	_, err := ResolveRelativeLinks(
		nil, nil,
		[]byte("[a](missing.md) and again [b](missing.md)"),
		dir, "", false, false, nil, false,
		"source.md", true,
	)

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "1 unresolved relative link(s)")
}
