package srv

import (
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/feeds"
	"srv.exe.dev/scraper"
)

type Server struct {
	Hostname string

	// Cache
	mu    sync.RWMutex
	cache map[string]*feedCache
}

type feedCache struct {
	rssXML  string
	fetched time.Time
}

const cacheTTL = 15 * time.Minute

func New(hostname string) *Server {
	return &Server{
		Hostname: hostname,
		cache:    make(map[string]*feedCache),
	}
}

func (s *Server) Serve(addr string) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /feed/motherduck", s.handleFeed(0))
	mux.HandleFunc("GET /feed/sprites", s.handleSpritesAtom)
	mux.HandleFunc("GET /feed/archil", s.handleFeed(2))
	slog.Info("starting server", "addr", addr)
	return http.ListenAndServe(addr, mux)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, indexHTML)
}

func (s *Server) handleSpritesAtom(w http.ResponseWriter, r *http.Request) {
	const atomURL = "https://fly.io/sprites-blog/feed.xml"
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(atomURL)
	if err != nil {
		slog.Error("Sprites Atom proxy failed", "error", err)
		http.Error(w, "Failed to fetch feed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		slog.Error("Sprites Atom proxy failed", "status", resp.StatusCode)
		http.Error(w, "Failed to fetch feed", http.StatusBadGateway)
		return
	}

	// Validate before proxying so an upstream error page is never served as a feed.
	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		http.Error(w, "Failed to read feed", http.StatusBadGateway)
		return
	}
	var atom struct {
		XMLName xml.Name `xml:"feed"`
		Entries []struct {
			Published string `xml:"published"`
		} `xml:"entry"`
	}
	if err := xml.Unmarshal(body, &atom); err != nil || atom.XMLName.Local != "feed" || len(atom.Entries) == 0 {
		slog.Error("Sprites Atom validation failed", "error", err, "entries", len(atom.Entries))
		http.Error(w, "Invalid upstream feed", http.StatusBadGateway)
		return
	}
	for _, entry := range atom.Entries {
		if _, err := time.Parse(time.RFC3339, entry.Published); err != nil {
			slog.Error("Sprites Atom publication date invalid", "date", entry.Published, "error", err)
			http.Error(w, "Invalid upstream feed dates", http.StatusBadGateway)
			return
		}
	}

	w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=900")
	w.Write(body)
	slog.Info("feed proxied", "source", "Sprites Blog", "posts", len(atom.Entries))
}

func (s *Server) handleFeed(srcIdx int) http.HandlerFunc {
	src := scraper.Sources[srcIdx]
	return func(w http.ResponseWriter, r *http.Request) {
		rssXML, err := s.getCachedFeed(src)
		if err != nil {
			slog.Error("feed generation failed", "source", src.Name, "error", err)
			http.Error(w, "Failed to generate feed", 500)
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=900")
		fmt.Fprint(w, rssXML)
	}
}

func (s *Server) getCachedFeed(src scraper.FeedSource) (string, error) {
	s.mu.RLock()
	if c, ok := s.cache[src.Name]; ok && time.Since(c.fetched) < cacheTTL {
		s.mu.RUnlock()
		return c.rssXML, nil
	}
	s.mu.RUnlock()

	// Fetch fresh
	posts, err := scraper.FetchPosts(src)
	if err != nil {
		return "", err
	}

	rssXML, err := buildRSS(src, posts)
	if err != nil {
		return "", err
	}

	s.mu.Lock()
	s.cache[src.Name] = &feedCache{rssXML: rssXML, fetched: time.Now()}
	s.mu.Unlock()

	slog.Info("feed refreshed", "source", src.Name, "posts", len(posts))
	return rssXML, nil
}

func buildRSS(src scraper.FeedSource, posts []scraper.Post) (string, error) {
	feed := &feeds.Feed{
		Title:       src.Name,
		Link:        &feeds.Link{Href: src.SiteURL},
		Description: fmt.Sprintf("RSS feed for %s", src.Name),
		Created:     time.Now(),
	}

	for _, p := range posts {
		item := &feeds.Item{
			Title:       p.Title,
			Link:        &feeds.Link{Href: p.URL},
			Description: p.Description,
			Created:     p.Date,
		}
		if p.Author != "" {
			item.Author = &feeds.Author{Name: p.Author}
		}
		if !p.Date.IsZero() {
			item.Id = p.URL
		}
		feed.Items = append(feed.Items, item)
	}

	return feed.ToRss()
}

const indexHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>RSS Feed Service</title>
<style>
  * { margin: 0; padding: 0; box-sizing: border-box; }
  body { font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif; background: #0f172a; color: #e2e8f0; min-height: 100vh; display: flex; align-items: center; justify-content: center; }
  .container { max-width: 600px; padding: 2rem; }
  h1 { font-size: 2rem; margin-bottom: 0.5rem; color: #f8fafc; }
  h1 span { color: #f97316; }
  .subtitle { color: #94a3b8; margin-bottom: 2rem; }
  .feed-card { background: #1e293b; border: 1px solid #334155; border-radius: 12px; padding: 1.5rem; margin-bottom: 1rem; transition: border-color 0.2s; }
  .feed-card:hover { border-color: #f97316; }
  .feed-name { font-size: 1.1rem; font-weight: 600; margin-bottom: 0.5rem; }
  .feed-url { display: inline-block; background: #0f172a; border: 1px solid #334155; border-radius: 6px; padding: 0.4rem 0.8rem; font-family: monospace; font-size: 0.85rem; color: #38bdf8; text-decoration: none; word-break: break-all; }
  .feed-url:hover { color: #f97316; }
  .rss-icon { display: inline-block; background: #f97316; color: #fff; font-weight: bold; font-size: 0.7rem; padding: 2px 6px; border-radius: 4px; margin-left: 0.5rem; vertical-align: middle; }
  footer { margin-top: 2rem; color: #64748b; font-size: 0.85rem; }
</style>
</head>
<body>
<div class="container">
  <h1><span>📡</span> RSS Feed Service</h1>
  <p class="subtitle">Auto-generated RSS feeds from blog pages</p>

  <div class="feed-card">
    <div class="feed-name">MotherDuck Blog <span class="rss-icon">RSS</span></div>
    <a class="feed-url" href="/feed/motherduck">/feed/motherduck</a>
  </div>

  <div class="feed-card">
    <div class="feed-name">Sprites Blog <span class="rss-icon">RSS</span></div>
    <a class="feed-url" href="/feed/sprites">/feed/sprites</a>
  </div>

  <div class="feed-card">
    <div class="feed-name">Archil Blog <span class="rss-icon">RSS</span></div>
    <a class="feed-url" href="/feed/archil">/feed/archil</a>
  </div>

  <footer>Feeds are cached for 15 minutes. Data is scraped from the original blog pages.</footer>
</div>
</body>
</html>
`
