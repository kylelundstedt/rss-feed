package scraper

import (
	"fmt"
	"io"
	"net/http"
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
		Name:    "Sprites Blog",
		SiteURL: "https://sprites.dev/blog/",
		Scrape:  scrapeSprites,
	},
}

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
	return src.Scrape(resp.Body)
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

// --- Sprites scraper ---

func scrapeSprites(body io.Reader) ([]Post, error) {
	doc, err := html.Parse(body)
	if err != nil {
		return nil, err
	}

	var posts []Post

	// Find all <article> elements
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "article" {
			post := parseSpritesArticle(n)
			if post.Title != "" && post.URL != "" {
				posts = append(posts, post)
			}
			return // don't recurse into article
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return posts, nil
}

func parseSpritesArticle(article *html.Node) Post {
	p := Post{}

	// Find the <a> with href
	var findLink func(*html.Node)
	findLink = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			href := getAttr(n, "href")
			if strings.Contains(href, "/blog/") {
				if strings.HasPrefix(href, "/") {
					p.URL = "https://sprites.dev" + href
				} else {
					p.URL = href
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			findLink(c)
		}
	}
	findLink(article)

	// Find h3 for title
	p.Title = findElementText(article, "h3")

	// Find <p> for description
	p.Description = findElementText(article, "p")

	// Find <time> for date
	var findTime func(*html.Node)
	findTime = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "time" {
			dt := getAttr(n, "datetime")
			if dt != "" {
				if d, err := time.Parse("2006-01-02", dt); err == nil {
					p.Date = d
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			findTime(c)
		}
	}
	findTime(article)

	// Find author - first <span> in the date container
	var findAuthor func(*html.Node)
	findAuthor = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "span" {
			text := textContent(n)
			if text != "" && text != "•" && p.Author == "" {
				p.Author = text
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			findAuthor(c)
		}
	}
	findAuthor(article)

	return p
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
		if n.Type == html.ElementNode && (n.Data == "h2" || n.Data == "h3" || n.Data == "h4") {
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
