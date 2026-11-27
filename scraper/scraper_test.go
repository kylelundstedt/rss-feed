package scraper

import (
	"strings"
	"testing"
	"time"
)

// Markup as served by archil.com/blog from late October 2026.
const archilCard = `<ul><li><a class="group" href="/post/beating-nvme-by-extending-posix">` +
	`<div><img src="/blog/x.jpg" alt=""/></div>` +
	`<span><span aria-hidden="true"></span>Engineering</span>` +
	`<h3>Beating NVMe by extending POSIX</h3>` +
	`<p>Deep engineering work for our largest customers.</p>` +
	`<p>Hunter Leath<span aria-hidden="true">·</span><time dateTime="2026-10-16">Oct 16, 2026</time></p>` +
	`</a></li><li><a href="/post/beating-nvme-by-extending-posix">duplicate</a></li></ul>`

func TestScrapeArchilHTML(t *testing.T) {
	posts, err := scrapeArchil(strings.NewReader(archilCard))
	if err != nil {
		t.Fatal(err)
	}
	if len(posts) != 1 {
		t.Fatalf("got %d posts, want 1", len(posts))
	}
	p := posts[0]
	want := Post{
		Title:       "Beating NVMe by extending POSIX",
		URL:         "https://archil.com/post/beating-nvme-by-extending-posix",
		Description: "Deep engineering work for our largest customers.",
		Author:      "Hunter Leath",
		Date:        time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC),
	}
	if p != want {
		t.Fatalf("got %+v\nwant %+v", p, want)
	}
}
