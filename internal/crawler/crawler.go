package crawler

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gocolly/colly/v2"
	"github.com/mmcdole/gofeed"

	"brain/internal/config"
)

type Page struct {
	URL    string
	Title  string
	Chunks []string
}

type Crawler struct {
	cfg config.CrawlerConfig
}

func New(cfg config.CrawlerConfig) *Crawler {
	return &Crawler{cfg: cfg}
}

func (c *Crawler) CrawlURL(ctx context.Context, startURL string, depth int) ([]Page, error) {
	if depth <= 0 {
		depth = c.cfg.MaxDepth
	}

	var (
		mu    sync.Mutex
		pages []Page
		seen  = map[string]bool{}
	)

	col := colly.NewCollector(
		colly.MaxDepth(depth),
		colly.Async(true),
		colly.UserAgent(c.cfg.UserAgent),
	)
	col.SetRequestTimeout(time.Duration(c.cfg.TimeoutSeconds) * time.Second)
	col.Limit(&colly.LimitRule{
		DomainGlob:  "*",
		Parallelism: 3,
		Delay:       300 * time.Millisecond,
	})

	col.OnHTML("html", func(e *colly.HTMLElement) {
		mu.Lock()
		defer mu.Unlock()
		if len(pages) >= c.cfg.MaxPages {
			return
		}
		u := e.Request.URL.String()
		if seen[u] {
			return
		}
		seen[u] = true

		e.DOM.Find("script,style,nav,footer,header,aside,.nav,.menu,.ad").Remove()

		title := strings.TrimSpace(e.ChildText("title"))
		body := clean(e.ChildText("body"))
		if len(body) < 100 {
			return
		}

		full := body
		if title != "" {
			full = title + "\n\n" + body
		}

		pages = append(pages, Page{
			URL:    u,
			Title:  title,
			Chunks: chunk(full, c.cfg.ChunkSize, c.cfg.ChunkOverlap),
		})
	})

	col.OnHTML("a[href]", func(e *colly.HTMLElement) {
		mu.Lock()
		tooMany := len(pages) >= c.cfg.MaxPages
		mu.Unlock()
		if tooMany {
			return
		}
		link := e.Request.AbsoluteURL(e.Attr("href"))
		if link != "" && !strings.Contains(link, "#") {
			e.Request.Visit(link)
		}
	})

	col.OnError(func(r *colly.Response, err error) {
		log.Printf("  crawler: %s → %v", r.Request.URL, err)
	})

	col.Visit(startURL)
	col.Wait()
	return pages, nil
}

func (c *Crawler) CrawlRSS(ctx context.Context, feedURL string) ([]Page, error) {
	fp := gofeed.NewParser()
	fp.UserAgent = c.cfg.UserAgent

	feed, err := fp.ParseURLWithContext(feedURL, ctx)
	if err != nil {
		return nil, err
	}

	var pages []Page
	for i, item := range feed.Items {
		if i >= c.cfg.MaxPages {
			break
		}

		body := item.Content
		if body == "" {
			body = item.Description
		}
		body = clean(stripHTML(body))

		parts := []string{}
		if item.Title != "" {
			parts = append(parts, "Title: "+item.Title)
		}
		if item.Published != "" {
			parts = append(parts, "Published: "+item.Published)
		}
		if body != "" {
			parts = append(parts, body)
		}

		full := strings.Join(parts, "\n\n")
		if len(full) < 30 {
			continue
		}

		link := item.Link
		if link == "" {
			link = feedURL
		}

		pages = append(pages, Page{
			URL:    link,
			Title:  item.Title,
			Chunks: chunk(full, c.cfg.ChunkSize, c.cfg.ChunkOverlap),
		})
	}
	return pages, nil
}

// ---- helpers ---------------------------------------------------------------

// chunk splits text into overlapping chunks at sentence boundaries.
// Each chunk contains ~size words; adjacent chunks share ~overlap words of context.
func chunk(text string, size, overlap int) []string {
	sentences := splitSentences(text)
	if len(sentences) == 0 {
		return nil
	}

	var chunks []string
	start := 0
	for start < len(sentences) {
		wordCount := 0
		end := start
		for end < len(sentences) {
			wordCount += len(strings.Fields(sentences[end]))
			end++
			if wordCount >= size {
				break
			}
		}

		ch := strings.TrimSpace(strings.Join(sentences[start:end], " "))
		if len(ch) > 30 {
			chunks = append(chunks, ch)
		}
		if end >= len(sentences) {
			break
		}

		// Walk back from end to find overlap start at a sentence boundary
		overlapWords := 0
		next := end - 1
		for next > start && overlapWords < overlap {
			overlapWords += len(strings.Fields(sentences[next]))
			next--
		}
		start = next + 1
		if start >= end {
			start = end
		}
	}
	return chunks
}

// splitSentences splits text at sentence-ending punctuation followed by whitespace.
func splitSentences(text string) []string {
	runes := []rune(text)
	var sentences []string
	var buf strings.Builder

	for i, r := range runes {
		buf.WriteRune(r)
		if r == '.' || r == '!' || r == '?' {
			next := i + 1
			if next >= len(runes) || unicode.IsSpace(runes[next]) {
				if s := strings.TrimSpace(buf.String()); s != "" {
					sentences = append(sentences, s)
				}
				buf.Reset()
			}
		}
	}
	if s := strings.TrimSpace(buf.String()); s != "" {
		sentences = append(sentences, s)
	}
	return sentences
}

func clean(s string) string {
	var b strings.Builder
	prev := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !prev {
				b.WriteRune(' ')
			}
			prev = true
		} else {
			b.WriteRune(r)
			prev = false
		}
	}
	return strings.TrimSpace(b.String())
}

func stripHTML(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		if r == '<' {
			in = true
		} else if r == '>' {
			in = false
			b.WriteRune(' ')
		} else if !in {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func IsRSS(url string) bool {
	u := strings.ToLower(url)
	return strings.Contains(u, "rss") ||
		strings.Contains(u, "feed") ||
		strings.Contains(u, "atom") ||
		strings.HasSuffix(u, ".xml")
}
