package page

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/kovetskiy/mark/v16/confluence"
	"github.com/kovetskiy/mark/v16/metadata"
	"github.com/reconquest/karma-go"
	"github.com/reconquest/pkg/log"
)

type LinkSubstitution struct {
	From string
	To   string
}

type markdownLink struct {
	full     string
	filename string
	hash     string
}

type unresolvedLink struct {
	target string
	reason string
}

var (
	// Matches absolute URLs such as https://, mailto: (2+ char scheme, so a
	// Windows drive letter is not a scheme) and protocol-relative targets.
	absoluteURLRe = regexp.MustCompile(`^(?:[a-zA-Z][a-zA-Z0-9+.-]+:|//)`)

	// Matches markdown links and inline images.
	// Group 1: optional leading "!" (image syntax, skipped by the caller)
	// Group 2: link text
	// Group 3: full link target (path + optional hash)
	// Group 4: file path portion
	// Group 5: hash portion
	// Link text allows backslash escapes and two levels of nested brackets.
	linkRe = regexp.MustCompile(
		`(!?)\[(` + linkTextRe + `)\]\(` + `(([^\)#]+)?#?([^\)]+)?)` + `\)`,
	)

	// A blank line ends a paragraph, so it cannot be part of link text.
	blankLineRe = regexp.MustCompile(`\n[ \t\r]*\n`)
)

const (
	linkTextChar   = `\\.|[^\[\]\\]`
	linkTextNested = `\[(?:` + linkTextChar + `|\[(?:` + linkTextChar + `)*\])*\]`
	linkTextRe     = `(?:` + linkTextChar + `|` + linkTextNested + `)*`
)

func ResolveRelativeLinks(
	api *confluence.API,
	meta *metadata.Meta,
	markdown []byte,
	base string,
	spaceFromCli string,
	titleFromH1 bool,
	titleFromFilename bool,
	parents []string,
	titleAppendGeneratedHash bool,
	sourceFile string,
	strictLinks bool,
) ([]LinkSubstitution, error) {
	matches := parseLinks(string(markdown))

	// If the user didn't provide --space, inherit the current document's space so
	// relative links can be resolved within the same space.
	spaceForLinks := spaceFromCli
	if spaceForLinks == "" && meta != nil {
		spaceForLinks = meta.Space
	}

	links := []LinkSubstitution{}
	unresolved := []unresolvedLink{}
	// SubstituteLinks replaces every occurrence of a target, so a repeated
	// target needs resolving, and reporting, only once.
	seen := map[string]bool{}
	for _, match := range matches {
		if seen[match.full] {
			continue
		}
		seen[match.full] = true

		log.Tracef(
			nil,
			"found a relative link: full=%s filename=%s hash=%s",
			match.full,
			match.filename,
			match.hash,
		)

		if absoluteURLRe.MatchString(match.full) {
			continue
		}

		resolved, reason, err := resolveLink(api, base, match, spaceForLinks, titleFromH1, titleFromFilename, parents, titleAppendGeneratedHash)
		if err != nil {
			return nil, karma.Format(err, "resolve link: %q", match.full)
		}

		if resolved == "" {
			if reason != "" && isMarkdownTarget(match.filename) {
				log.Warningf(
					nil,
					"%s: unable to resolve relative link %q: %s",
					sourceFile,
					match.full,
					reason,
				)
				unresolved = append(unresolved, unresolvedLink{target: match.full, reason: reason})
			}
			continue
		}

		links = append(links, LinkSubstitution{
			From: match.full,
			To:   resolved,
		})
	}

	if strictLinks && len(unresolved) > 0 {
		var sb strings.Builder
		for _, u := range unresolved {
			sb.WriteString(fmt.Sprintf("\n  %s: %s", u.target, u.reason))
		}
		return nil, fmt.Errorf(
			"%s: %d unresolved relative link(s):%s",
			sourceFile,
			len(unresolved),
			sb.String(),
		)
	}

	return links, nil
}

func isMarkdownTarget(filename string) bool {
	if decoded, err := url.PathUnescape(filename); err == nil {
		filename = decoded
	}
	ext := filepath.Ext(filename)
	return strings.EqualFold(ext, ".md") || strings.EqualFold(ext, ".markdown")
}

// resolveLink returns the resolved URL, or an empty string and a reason when
// the link was left unchanged. Real failures are returned as errors.
func resolveLink(
	api *confluence.API,
	base string,
	link markdownLink,
	spaceForLinks string,
	titleFromH1 bool,
	titleFromFilename bool,
	parents []string,
	titleAppendGeneratedHash bool,
) (string, string, error) {
	var result string

	if len(link.filename) > 0 {
		path := filepath.Join(base, link.filename)

		log.Tracef(nil, "filepath: %s", path)
		stat, err := os.Stat(path)
		if err != nil {
			// The path may be percent-encoded (e.g. %20 for a space).
			if decoded, derr := url.PathUnescape(link.filename); derr == nil && decoded != link.filename {
				path = filepath.Join(base, decoded)
				log.Tracef(nil, "decoded filepath: %s", path)
				stat, err = os.Stat(path)
			}
		}
		if err != nil {
			return "", "file not found: " + path, nil
		}

		if stat.IsDir() {
			return "", "target is a directory: " + path, nil
		}

		linkContents, err := os.ReadFile(path)
		if err != nil {
			return "", "", karma.Format(err, "read file: %s", path)
		}

		contentType := http.DetectContentType(linkContents)
		// Check if the MIME type starts with "text/"
		if !strings.HasPrefix(contentType, "text/") {
			log.Debugf(nil, "Ignoring link to file %q: detected content type %v", path, contentType)
			return "", fmt.Sprintf("not a text file (detected %s): %s", contentType, path), nil
		}

		if !isMarkdownTarget(link.filename) {
			if !metadata.HasPageHeader(linkContents) {
				return "", "", nil
			}
			titleFromH1, titleFromFilename = false, false
		}

		linkContents = bytes.ReplaceAll(
			linkContents,
			[]byte("\r\n"),
			[]byte("\n"),
		)

		linkMeta, _, err := metadata.ExtractMeta(linkContents, spaceForLinks, titleFromH1, titleFromFilename, path, parents, titleAppendGeneratedHash, "", "")
		if err != nil {
			log.Errorf(
				err,
				"unable to extract metadata from %q; ignoring the relative link",
				path,
			)

			return "", fmt.Sprintf("metadata could not be parsed: %s: %v", path, err), nil
		}

		if linkMeta == nil {
			return "", "target has no mark metadata (no Space/Title or PageID header): " + path, nil
		}

		log.Tracef(
			nil,
			"extracted metadata: space=%s title=%s pageID=%s",
			linkMeta.Space,
			linkMeta.Title,
			linkMeta.PageID,
		)

		if linkMeta.PageID != "" {
			// Linked file has a PageID; generate tiny link directly without API search.
			result, err = GenerateTinyLink(api.BaseURL, linkMeta.PageID)
			if err != nil {
				return "", "", karma.Format(
					err,
					"generate tiny link for PageID %s from %s",
					linkMeta.PageID,
					path,
				)
			}
		} else {
			if linkMeta.Title == "" {
				// An empty title would make the API return an arbitrary page.
				return "", "target has no title or PageID: " + path, nil
			}

			result, err = getConfluenceLink(api, linkMeta.Space, linkMeta.Title)
			if err != nil {
				return "", "", karma.Format(
					err,
					"find confluence page: %s / %s / %s",
					path,
					linkMeta.Space,
					linkMeta.Title,
				)
			}

			if result == "" {
				return "", fmt.Sprintf(
					"page not found in Confluence (space %q, title %q)",
					linkMeta.Space,
					linkMeta.Title,
				), nil
			}
		}

		if result == "" {
			return "", "target resolved to an empty link: " + path, nil
		}
	}

	if len(link.hash) > 0 {
		result = result + "#" + link.hash
	}

	return result, "", nil
}

func SubstituteLinks(markdown []byte, links []LinkSubstitution) []byte {
	for _, link := range links {
		if link.From == link.To {
			continue
		}

		log.Tracef(nil, "substitute link: %q -> %q", link.From, link.To)

		markdown = bytes.ReplaceAll(
			markdown,
			[]byte(fmt.Sprintf("](%s)", link.From)),
			[]byte(fmt.Sprintf("](%s)", link.To)),
		)
	}

	return markdown
}

func parseLinks(markdown string) []markdownLink {
	matches := linkRe.FindAllStringSubmatch(markdown, -1)

	links := make([]markdownLink, 0, len(matches))
	for _, match := range matches {
		if match[1] == "!" || blankLineRe.MatchString(match[2]) {
			continue
		}
		links = append(links, markdownLink{
			full:     match[3],
			filename: match[4],
			hash:     match[5],
		})
	}

	return links
}

// getConfluenceLink builds a stable Confluence tiny link for the given page or blog post.
// Tiny links use the format {baseURL}/x/{encodedPageID} and are immune to
// Cloud-specific URL variations like /ex/confluence/<cloudId>/wiki/...
func getConfluenceLink(
	api *confluence.API,
	space, title string,
) (string, error) {
	// Try to find as a page first
	page, err := api.FindPage(space, title, "page")
	if err != nil {
		return "", karma.Format(err, "api: find page")
	}

	// If not found as a page, try to find as a blog post
	if page == nil {
		page, err = api.FindPage(space, title, "blogpost")
		if err != nil {
			return "", karma.Format(err, "api: find blogpost")
		}
	}

	if page == nil {
		return "", nil
	}

	// Prefer the base URL from the API response (_links.base) as it contains
	// the canonical user-facing wiki URL (e.g., https://tenant.atlassian.net/wiki).
	// Fall back to api.BaseURL if _links.base is not available.
	baseURL := page.Links.Base
	if baseURL == "" {
		baseURL = api.BaseURL
	}

	tiny, err := GenerateTinyLink(baseURL, page.ID)
	if err != nil {
		return "", karma.Format(err, "generate tiny link for page %s", page.ID)
	}

	return tiny, nil
}

// GenerateTinyLink generates a Confluence tiny link from a page ID.
// The algorithm converts the page ID to a little-endian 32-bit byte array,
// base64-encodes it, and applies URL-safe transformations.
// Format: {baseURL}/x/{encodedID}
//
// Reference: https://support.atlassian.com/confluence/kb/how-to-programmatically-generate-the-tiny-link-of-a-confluence-page
func GenerateTinyLink(baseURL string, pageID string) (string, error) {
	id, err := strconv.ParseUint(pageID, 10, 64)
	if err != nil {
		return "", fmt.Errorf("invalid page ID %q: %w", pageID, err)
	}

	encoded := encodeTinyLinkID(id)
	baseURL = strings.TrimSuffix(baseURL, "/")

	return baseURL + "/x/" + encoded, nil
}

// encodeTinyLinkID encodes a page ID into the Confluence tiny link format.
// This is the core algorithm extracted for testability.
func encodeTinyLinkID(id uint64) string {
	// Pack as little-endian. Use 8 bytes to support large page IDs,
	// but the base64 trimming will remove unnecessary trailing zeros.
	buf := make([]byte, 8)
	binary.LittleEndian.PutUint64(buf, id)

	// Trim trailing zero bytes (they become 'A' padding in base64)
	for len(buf) > 1 && buf[len(buf)-1] == 0 {
		buf = buf[:len(buf)-1]
	}

	// Base64 encode
	encoded := base64.StdEncoding.EncodeToString(buf)

	// Transform to URL-safe format:
	// - Strip '=' padding
	// - Replace '/' with '-'
	// - Replace '+' with '_'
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

	return result.String()
}
