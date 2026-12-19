package feeds

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Item is one news item from a feed, already cleaned: plain text on one line,
// no markup, no control or invisible characters, bounded in length.
type Item struct {
	Title     string
	Snippet   string
	Link      string    // http or https only; empty if the feed gave none that is safe
	Published time.Time // zero if the feed gave no usable date
	Feed      string    // URL of the feed it came from
}

const (
	maxTitle   = 200
	maxSnippet = 300
	maxLink    = 500
)

type rssItem struct {
	Title       string `xml:"title"`
	Link        string `xml:"link"`
	Description string `xml:"description"`
	Encoded     string `xml:"http://purl.org/rss/1.0/modules/content/ encoded"`
	PubDate     string `xml:"pubDate"`
	DCDate      string `xml:"http://purl.org/dc/elements/1.1/ date"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
}

type atomEntry struct {
	Title     string     `xml:"title"`
	Links     []atomLink `xml:"link"`
	Summary   string     `xml:"summary"`
	Content   string     `xml:"content"`
	Updated   string     `xml:"updated"`
	Published string     `xml:"published"`
}

type feedDoc struct {
	XMLName xml.Name
	Channel struct {
		Items []rssItem `xml:"item"`
	} `xml:"channel"`
	RootItems []rssItem   `xml:"item"` // RSS 1.0 (RDF) puts items beside the channel
	Entries   []atomEntry `xml:"entry"`
}

// Parse reads RSS 2.0, RSS 1.0 or Atom. It never fetches anything and never
// expands entities beyond the five predefined ones.
func Parse(data []byte, feedURL string) ([]Item, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.CharsetReader = charsetReader
	var doc feedDoc
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("not a readable RSS or Atom feed: %w", err)
	}
	root := strings.ToLower(doc.XMLName.Local)
	var out []Item
	switch root {
	case "rss", "rdf":
		items := doc.Channel.Items
		if len(items) == 0 {
			items = doc.RootItems
		}
		for _, it := range items {
			body := it.Description
			if body == "" {
				body = it.Encoded
			}
			out = appendItem(out, feedURL, it.Title, body, it.Link, firstTime(it.PubDate, it.DCDate))
		}
	case "feed":
		for _, e := range doc.Entries {
			body := e.Summary
			if body == "" {
				body = e.Content
			}
			out = appendItem(out, feedURL, e.Title, body, atomHref(e.Links), firstTime(e.Published, e.Updated))
		}
	default:
		return nil, fmt.Errorf("not an RSS or Atom feed (root element <%s>)", doc.XMLName.Local)
	}
	return out, nil
}

func appendItem(out []Item, feedURL, title, body, link string, t time.Time) []Item {
	title = Clean(title, maxTitle)
	if title == "" {
		return out
	}
	snippet := Clean(body, maxSnippet)
	if strings.EqualFold(snippet, title) {
		snippet = ""
	}
	return append(out, Item{Title: title, Snippet: snippet, Link: cleanLink(link), Published: t, Feed: feedURL})
}

func atomHref(links []atomLink) string {
	for _, l := range links {
		if l.Rel == "" || l.Rel == "alternate" {
			return l.Href
		}
	}
	return ""
}

var dateLayouts = []string{
	time.RFC1123Z, time.RFC1123, time.RFC822Z, time.RFC822, time.RFC3339, time.RFC3339Nano,
	"Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST", "Mon, 2 Jan 2006 15:04 -0700",
	"2 Jan 2006 15:04:05 -0700", "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02",
}

func firstTime(vals ...string) time.Time {
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		for _, l := range dateLayouts {
			if t, err := time.Parse(l, v); err == nil {
				return t.UTC()
			}
		}
	}
	return time.Time{}
}

var (
	scriptRe = regexp.MustCompile(`(?is)<(script|style)\b[^>]*>.*?</(script|style)\s*>`)
	tagRe    = regexp.MustCompile(`(?s)<[^>]*>`)
)

// Clean turns feed text into something safe to put on one line of a prompt and
// on a web page: markup removed, entities decoded, control, invisible and
// direction-changing characters removed, whitespace (including newlines)
// collapsed to single spaces, angle brackets removed, and the result cut at a
// word boundary to at most max characters.
//
// The newline and bracket rules matter. A prompt lists one item per line as
// "[id] source | title - snippet"; text that could start a new line or close
// the block around the items could forge another item or an instruction.
func Clean(s string, max int) string {
	for i := 0; i < 2; i++ { // twice: descriptions are often entity-encoded HTML
		s = scriptRe.ReplaceAllString(s, " ")
		s = tagRe.ReplaceAllString(s, " ")
		s = html.UnescapeString(s)
	}
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '<' || r == '>':
			return ' '
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), unicode.Is(unicode.Co, r), unicode.Is(unicode.Cs, r), r == unicode.ReplacementChar:
			return -1
		}
		return r
	}, s)
	return Clip(strings.Join(strings.Fields(s), " "), max)
}

// Clip cuts s to at most n characters at a word boundary and marks the cut
// with an ellipsis. It counts characters, never splitting a multi-byte one.
func Clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := r[:n-1]
	for i := len(cut) - 1; i > n/2; i-- {
		if cut[i] == ' ' {
			cut = cut[:i]
			break
		}
	}
	return strings.TrimRight(string(cut), " ,;:.") + "…"
}

func cleanLink(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxLink {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ""
		}
	}
	// Drop analytics tracking parameters: the link goes to the reader's browser,
	// and campaign tags tell the publisher nothing the reader asked to share.
	if u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			if strings.HasPrefix(strings.ToLower(k), "utm_") || k == "fbclid" || k == "gclid" {
				q.Del(k)
			}
		}
		u.RawQuery = q.Encode()
	}
	u.Fragment = ""
	return u.String()
}

// charsetReader supports the legacy encodings real feeds still use, without a
// dependency: ISO-8859-1 and Windows-1252 are converted by table.
func charsetReader(label string, in io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "utf-8", "utf8", "us-ascii", "ascii":
		return in, nil
	case "iso-8859-1", "latin1", "latin-1", "iso8859-1", "windows-1252", "cp1252", "iso-8859-15":
		b, err := io.ReadAll(in)
		if err != nil {
			return nil, err
		}
		var sb strings.Builder
		for _, c := range b {
			if c >= 0x80 && c <= 0x9f {
				if r, ok := cp1252[c]; ok {
					sb.WriteRune(r)
					continue
				}
			}
			sb.WriteRune(rune(c))
		}
		return strings.NewReader(sb.String()), nil
	}
	return nil, errors.New("unsupported character set " + label)
}

var cp1252 = map[byte]rune{
	0x80: 0x20AC, 0x82: 0x201A, 0x83: 0x0192, 0x84: 0x201E, 0x85: 0x2026, 0x86: 0x2020, 0x87: 0x2021,
	0x88: 0x02C6, 0x89: 0x2030, 0x8A: 0x0160, 0x8B: 0x2039, 0x8C: 0x0152, 0x8E: 0x017D,
	0x91: 0x2018, 0x92: 0x2019, 0x93: 0x201C, 0x94: 0x201D, 0x95: 0x2022, 0x96: 0x2013, 0x97: 0x2014,
	0x98: 0x02DC, 0x99: 0x2122, 0x9A: 0x0161, 0x9B: 0x203A, 0x9C: 0x0153, 0x9E: 0x017E, 0x9F: 0x0178,
}
