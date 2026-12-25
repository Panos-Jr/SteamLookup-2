package steam

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"time"

	"steamlookup/internal/netx"
)

// WikiHit is one PCGamingWiki search result.
type WikiHit struct {
	Title   string `json:"title"`
	Snippet string `json:"snippet"`
	URL     string `json:"url"`
}

var (
	reHTMLTags   = regexp.MustCompile(`<[^>]+>`)
	reMultiSpace = regexp.MustCompile(`\s+`)
)

// SearchWiki searches PCGamingWiki by game name. It is used for games that are
// not on Steam — GOG, Epic, console, and so on.
func SearchWiki(ctx context.Context, c *netx.Client, term string) ([]WikiHit, error) {
	term = strings.TrimSpace(term)
	if term == "" {
		return []WikiHit{}, nil
	}
	q := url.Values{}
	q.Set("action", "query")
	q.Set("list", "search")
	q.Set("srsearch", term)
	q.Set("srnamespace", "0")
	q.Set("srlimit", "20")
	q.Set("format", "json")
	var raw struct {
		Query struct {
			Search []struct {
				Title   string `json:"title"`
				Snippet string `json:"snippet"`
			} `json:"search"`
		} `json:"query"`
	}
	if _, err := c.GetJSON(ctx, netx.Request{
		URL: "https://www.pcgamingwiki.com/w/api.php?" + q.Encode(),
		TTL: 5 * time.Minute, UA: netx.AppUA}, &raw); err != nil {
		return nil, err
	}
	hits := make([]WikiHit, 0, len(raw.Query.Search))
	for _, s := range raw.Query.Search {
		hits = append(hits, WikiHit{
			Title:   s.Title,
			Snippet: wikiStrip(s.Snippet),
			URL:     WikiPageURL(s.Title),
		})
	}
	return hits, nil
}

// WikiPageURL is the page URL for a PCGamingWiki title.
func WikiPageURL(title string) string {
	return "https://www.pcgamingwiki.com/wiki/" + url.PathEscape(strings.ReplaceAll(title, " ", "_"))
}

func wikiStrip(s string) string {
	s = reHTMLTags.ReplaceAllString(s, "")
	return strings.TrimSpace(reMultiSpace.ReplaceAllString(s, " "))
}