package scraper

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// Post represents a blog post scraped from a site.
type Post struct {
	Title       string
	URL         string
	Description string
	Author      string
	Date        time.Time
}

// FeedSource describes a blog to scrape.
type FeedSource struct {
	Name    string
	SiteURL string
	Scrape  func(body io.Reader) ([]Post, error)
}

var Sources = []FeedSource{
	{
		Name:    "MotherDuck Blog",
		SiteURL: "https://motherduck.com/blog/",
		Scrape:  scrapeMotherDuck,
	},
	{
		Name:    "Archil Blog",
		SiteURL: "https://archil.com/blog/",
		Scrape:  scrapeArchil,
	},
}

// maxResponseBytes limits how much data we'll read from an upstream site.
// 10 MB is generous for any blog listing page.
const maxResponseBytes = 10 << 20

func FetchPosts(src FeedSource) ([]Post, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	req, err := http.NewRequest("GET", src.SiteURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "RSSFeedBot/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", src.SiteURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("fetch %s: status %d", src.SiteURL, resp.StatusCode)
	}
	limited := io.LimitReader(resp.Body, maxResponseBytes)
	posts, err := src.Scrape(limited)
	if err != nil {
		return nil, err
	}
	if len(posts) == 0 {
		return nil, fmt.Errorf("scrape %s: no posts found (upstream markup may have changed)", src.SiteURL)
	}
	sort.SliceStable(posts, func(i, j int) bool {
		if posts[i].Date.IsZero() != posts[j].Date.IsZero() {
			return !posts[i].Date.IsZero()
		}
		return posts[i].Date.After(posts[j].Date)
	})
	return posts, nil
}

// --- MotherDuck scraper ---
// Note: Go's html parser splits <a> tags that contain block elements (like <div>)
// into multiple fragments. The card-text-wrapper div and its contents (h2, p)
// become siblings of the <a> fragments rather than children. We handle this by
// collecting all <a class="card-container"> fragments grouped by href, then
// also scanning their sibling elements for title/description/date content.

func scrapeMotherDuck(body io.Reader) ([]Post, error) {
	doc, err := html.Parse(body)
	if err != nil {
		return nil, err
	}

	cards := map[string]*mdCardData{}
	var order []string

	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			href := getAttr(n, "href")
			class := getAttr(n, "class")
			if strings.Contains(class, "card-container") && strings.Contains(href, "/blog/") && href != "/blog/" {
				// Normalize href
				cleanHref := href
				if idx := strings.Index(cleanHref, "?"); idx != -1 {
					cleanHref = cleanHref[:idx]
				}

				cd, exists := cards[cleanHref]
				if !exists {
					cd = &mdCardData{href: cleanHref}
					cards[cleanHref] = cd
					order = append(order, cleanHref)
				}

				// Search inside this <a> fragment
				extractMotherDuckContent(n, cd)

				// Search siblings until the next card-container <a>
				for s := n.NextSibling; s != nil; s = s.NextSibling {
					if s.Type == html.ElementNode {
						if s.Data == "a" && strings.Contains(getAttr(s, "class"), "card-container") {
							break
						}
						extractMotherDuckContent(s, cd)
					}
				}
				return // don't recurse into card children (we already handled them)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	var posts []Post
	for _, href := range order {
		cd := cards[href]
		if cd.title == "" {
			continue
		}
		url := href
		if strings.HasPrefix(url, "/") {
			url = "https://motherduck.com" + url
		}
		posts = append(posts, Post{
			Title:       cd.title,
			URL:         url,
			Description: cd.description,
			Author:      cd.author,
			Date:        cd.date,
		})
	}
	return posts, nil
}

type mdCardData struct {
	href        string
	title       string
	description string
	author      string
	date        time.Time
}

func extractMotherDuckContent(n *html.Node, cd *mdCardData) {
	// Check if this node is a heading
	if n.Type == html.ElementNode && (n.Data == "h2" || n.Data == "h3" || n.Data == "h4") {
		if cd.title == "" {
			cd.title = textContent(n)
		}
		return
	}

	// Check if this node is a <p>
	if n.Type == html.ElementNode && n.Data == "p" {
		t := textContent(n)
		if t != "" {
			// Date pattern: YYYY/MM/DD - Author
			if len(t) >= 10 && t[4] == '/' && t[7] == '/' {
				parts := strings.SplitN(t, " - ", 2)
				if len(parts) == 2 {
					cd.author = strings.TrimSpace(parts[1])
				}
				dateStr := strings.TrimSpace(parts[0])
				if d, err := time.Parse("2006/01/02", dateStr); err == nil {
					cd.date = d
				}
			} else if cd.description == "" && len(t) > 20 {
				cd.description = t
			}
		}
		return
	}

	// Recurse into children
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		extractMotherDuckContent(c, cd)
	}
}

// --- Archil scraper ---
// archil.com is a Next.js app that renders client-side. The blog data is
// embedded in RSC (React Server Components) payload inside <script> tags.
// We extract the structured data by scanning for the JSON patterns with
// href:"/post/..." entries and their associated title, description, date, author.

func scrapeArchil(body io.Reader) ([]Post, error) {
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	// Since late October 2026 the blog index is server-rendered HTML: each post
	// is an <a href="/post/..."> card. Prefer that; fall back to the RSC payload.
	if posts, err := scrapeArchilHTML(raw); err == nil && len(posts) > 0 {
		return posts, nil
	}
	// The RSC payload is inside JS strings with escaped quotes.
	// Unescape \" to " so our string matching works uniformly.
	src := strings.ReplaceAll(string(raw), `\"`, `"`)

	var posts []Post
	seen := map[string]bool{}

	// Current Archil pages include an explicit posts array in the RSC payload.
	// Parse it first; the featured post is represented separately below.
	if idx := strings.Index(src, `"posts":[`); idx != -1 {
		start := idx + len(`"posts":`)
		if rawArray, ok := extractJSONArray(src[start:]); ok {
			var entries []struct {
				Slug    string `json:"slug"`
				Title   string `json:"title"`
				Date    string `json:"date"`
				Author  string `json:"author"`
				Excerpt string `json:"excerpt"`
			}
			if err := json.Unmarshal([]byte(rawArray), &entries); err == nil {
				for _, entry := range entries {
					if entry.Slug == "" || entry.Title == "" {
						continue
					}
					href := "/post/" + entry.Slug
					post := Post{
						Title:       entry.Title,
						URL:         "https://archil.com" + href,
						Description: entry.Excerpt,
						Author:      entry.Author,
					}
					post.Date, _ = time.Parse("2006-01-02", entry.Date)
					posts = append(posts, post)
					seen[href] = true
				}
			}
		}
	}

	// Find all /post/ hrefs and extract surrounding context (including featured post).
	const marker = `"href":"/post/`
	searchSrc := src
	for {
		idx := strings.Index(searchSrc, marker)
		if idx == -1 {
			break
		}
		// Extract the href value
		hrefStart := idx + len(`"href":"`)
		hrefEnd := strings.Index(searchSrc[hrefStart:], `"`)
		if hrefEnd == -1 {
			searchSrc = searchSrc[idx+len(marker):]
			continue
		}
		href := searchSrc[hrefStart : hrefStart+hrefEnd]

		if seen[href] {
			searchSrc = searchSrc[idx+len(marker):]
			continue
		}
		seen[href] = true

		// Get a chunk of text around this area to extract fields
		absIdx := len(src) - len(searchSrc) + idx
		chunkStart := absIdx
		if chunkStart > 200 {
			chunkStart = absIdx - 200
		}
		chunkEnd := absIdx + 6000
		if chunkEnd > len(src) {
			chunkEnd = len(src)
		}
		chunk := src[chunkStart:chunkEnd]

		post := Post{
			URL: "https://archil.com" + href,
		}

		// Extract children strings from the RSC JSON payload near this card.
		post.Title = extractRSCChildText(chunk, `"h2"`)
		post.Description = extractRSCChildText(chunk, `"p"`)

		// Extract all span children values for date and author
		spanValues := extractAllRSCSpanTexts(chunk)
		for _, s := range spanValues {
			if len(s) == 10 && s[4] == '-' && s[7] == '-' {
				if d, err := time.Parse("2006-01-02", s); err == nil {
					post.Date = d
				}
			}
		}
		// Author: find span text that isn't a date, category, bullet, or read time
		for _, s := range spanValues {
			if s != "" && s != "\u2022" &&
				!strings.Contains(s, "min read") &&
				!(len(s) == 10 && s[4] == '-' && s[7] == '-') &&
				!isAllUpper(s) {
				post.Author = s
				break
			}
		}

		if post.Title != "" {
			posts = append(posts, post)
		}

		searchSrc = searchSrc[idx+len(marker):]
	}

	return posts, nil
}

// scrapeArchilHTML parses the server-rendered blog index. Each card is
//
//	<a href="/post/<slug>">
//	  <span>Category</span><h3>Title</h3><p>Excerpt</p>
//	  <p>Author<span>·</span><time datetime="YYYY-MM-DD">...</time></p>
//	</a>
func scrapeArchilHTML(raw []byte) ([]Post, error) {
	doc, err := html.Parse(strings.NewReader(string(raw)))
	if err != nil {
		return nil, err
	}
	var posts []Post
	seen := map[string]bool{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			href := getAttr(n, "href")
			if strings.HasPrefix(href, "/post/") && !seen[href] {
				seen[href] = true
				post := Post{URL: "https://archil.com" + href, Title: findHeadingText(n)}
				var eachP func(*html.Node)
				eachP = func(c *html.Node) {
					if c.Type == html.ElementNode && c.Data == "p" {
						if t := findElement(c, "time"); t != nil {
							post.Date, _ = time.Parse("2006-01-02", getAttr(t, "datetime"))
							author := textContent(c)
							if i := strings.Index(author, "·"); i != -1 {
								author = author[:i]
							}
							post.Author = strings.TrimSpace(author)
						} else if post.Description == "" {
							post.Description = textContent(c)
						}
						return
					}
					for k := c.FirstChild; k != nil; k = k.NextSibling {
						eachP(k)
					}
				}
				eachP(n)
				if post.Title != "" {
					posts = append(posts, post)
				}
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return posts, nil
}

// findElement returns the first descendant element named tag, or nil.
func findElement(n *html.Node, tag string) *html.Node {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.Data == tag {
			return c
		}
		if found := findElement(c, tag); found != nil {
			return found
		}
	}
	return nil
}

// extractJSONArray returns the first complete JSON array at the start of s.
func extractJSONArray(s string) (string, bool) {
	start := strings.IndexByte(s, '[')
	if start == -1 {
		return "", false
	}
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inString {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return s[start : i+1], true
			}
		}
	}
	return "", false
}

// extractRSCChildText finds the "children" string value after a tag marker in RSC JSON.
func extractRSCChildText(chunk, tag string) string {
	idx := strings.Index(chunk, tag)
	if idx == -1 {
		return ""
	}
	rest := chunk[idx:]
	cIdx := strings.Index(rest, `"children":"`)
	if cIdx == -1 {
		return ""
	}
	start := cIdx + len(`"children":"`)
	end := strings.Index(rest[start:], `"`)
	if end == -1 {
		return ""
	}
	return rest[start : start+end]
}

// extractAllRSCSpanTexts finds all "span" elements' children text values.
func extractAllRSCSpanTexts(chunk string) []string {
	var results []string
	remaining := chunk
	for {
		idx := strings.Index(remaining, `"span"`)
		if idx == -1 {
			break
		}
		rest := remaining[idx:]
		cIdx := strings.Index(rest, `"children":"`)
		if cIdx == -1 || cIdx > 200 {
			remaining = remaining[idx+6:]
			continue
		}
		start := cIdx + len(`"children":"`)
		end := strings.Index(rest[start:], `"`)
		if end == -1 {
			remaining = remaining[idx+6:]
			continue
		}
		results = append(results, rest[start:start+end])
		remaining = remaining[idx+6:]
	}
	return results
}

func isAllUpper(s string) bool {
	if len(s) > 20 {
		return false
	}
	for _, r := range s {
		if r >= 'a' && r <= 'z' {
			return false
		}
	}
	return true
}

// --- HTML helpers ---

func getAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func textContent(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			sb.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.TrimSpace(sb.String())
}

func findHeadingText(n *html.Node) string {
	var result string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if result != "" {
			return
		}
		if n.Type == html.ElementNode && (n.Data == "h1" || n.Data == "h2" || n.Data == "h3" || n.Data == "h4") {
			result = textContent(n)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return result
}

func findElementText(root *html.Node, tag string) string {
	var result string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if result != "" {
			return
		}
		if n.Type == html.ElementNode && n.Data == tag {
			result = textContent(n)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return result
}

func collectTexts(n *html.Node) []string {
	var texts []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && (n.Data == "p" || n.Data == "span") {
			t := textContent(n)
			if t != "" && len(t) > 5 {
				texts = append(texts, t)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return texts
}
