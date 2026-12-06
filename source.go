package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// BookMetadata is one record in the spec's shape. Fields after the blank line are optional
// extensions BookOrbit reads; other apps ignore them.
type BookMetadata struct {
	ProviderID    string   `json:"providerId"`
	MediaType     string   `json:"mediaType,omitempty"`
	Title         string   `json:"title"`
	Subtitle      string   `json:"subtitle,omitempty"`
	Authors       []string `json:"authors,omitempty"`
	Narrators     []string `json:"narrators,omitempty"`
	Publisher     string   `json:"publisher,omitempty"`
	PublishedYear string   `json:"publishedYear,omitempty"`
	Description   string   `json:"description,omitempty"`
	Cover         string   `json:"cover,omitempty"`
	ISBN13        string   `json:"isbn13,omitempty"`
	ISBN10        string   `json:"isbn10,omitempty"`
	Genres        []string `json:"genres,omitempty"`
	Series        []Series `json:"series,omitempty"`
	LanguageCode  string   `json:"languageCode,omitempty"`
	Pages         int      `json:"pages,omitempty"`

	Rating      *float64 `json:"rating,omitempty"`
	RatingCount *int     `json:"ratingCount,omitempty"`
	URL         string   `json:"url,omitempty"`
}

type Series struct {
	Series         string   `json:"series"`
	SequenceNumber *float64 `json:"sequenceNumber,omitempty"`
}

// Query is what a client asked for, already trimmed.
type Query struct {
	Title, Author, ISBN, MediaType string
	Limit                          int
}

// SearchResult is the matches, best first. Partial is set when some of them could not be fully
// fetched, so BookOrbit does not cache the answer as complete.
type SearchResult struct {
	Matches []BookMetadata
	Partial bool
}

// RateLimitedError tells the client to back off instead of counting the call as a failure.
type RateLimitedError struct{ RetryAfterSeconds int }

func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("rate limited for %ds", e.RetryAfterSeconds)
}

// Source answers searches and lookups. Lookup returns nil for an id that does not exist. Return an
// error for anything else that goes wrong, never an empty list: an empty list tells the client the
// book is not there.
type Source interface {
	Search(ctx context.Context, q Query) (SearchResult, error)
	Lookup(ctx context.Context, id string) (*BookMetadata, error)
}

// Longer than this in the pacer's queue and the caller is told to come back later instead.
const maxQueueWait = 15 * time.Second

// How many candidates to ask NB for, so ranking has editions to choose between.
const nbPageSize = 20

// How many description lookups run at once.
const enrichConcurrency = 4

var nbID = regexp.MustCompile(`^[0-9a-f]{32}$`)

type sourceConfig struct {
	NBAPI       string // Nasjonalbiblioteket catalogue API, e.g. https://api.nb.no/catalog/v1
	ContentsAPI string // Sikt's publisher-description API, e.g. https://api.bibs.aws.unit.no/contents
	CoverBase   string // where the contents API's image paths are served from
	UserAgent   string
	Interval    time.Duration // minimum gap between calls to NB
	Enrich      bool          // fetch descriptions and publisher covers
}

type nbSource struct {
	cfg    sourceConfig
	client *http.Client
	pacer  *pacer
}

func newNBSource(cfg sourceConfig) *nbSource {
	cfg.NBAPI = strings.TrimRight(cfg.NBAPI, "/")
	cfg.ContentsAPI = strings.TrimRight(cfg.ContentsAPI, "/")
	if cfg.CoverBase != "" && !strings.HasSuffix(cfg.CoverBase, "/") {
		cfg.CoverBase += "/"
	}
	return &nbSource{
		cfg:    cfg,
		client: &http.Client{Timeout: 10 * time.Second},
		pacer:  &pacer{interval: cfg.Interval},
	}
}

func (s *nbSource) Search(ctx context.Context, q Query) (SearchResult, error) {
	// NB's catalogue has no audiobooks, so answer none rather than offering a printed book.
	if q.MediaType == "audiobook" {
		return SearchResult{}, nil
	}
	isbn := normalizeISBN(q.ISBN)
	title := q.Title
	// Someone typing an ISBN into the search box means the ISBN.
	if isbn == "" {
		if asISBN := normalizeISBN(title); asISBN != "" {
			isbn, title = asISBN, ""
		}
	}

	var items []nbItem
	if isbn != "" {
		found, err := s.searchNB(ctx, "isbn:"+isbn)
		if err != nil {
			return SearchResult{}, err
		}
		for _, item := range found {
			if item.hasISBN(isbn) {
				items = append(items, item)
			}
		}
	}
	if len(items) == 0 && title != "" {
		found, err := s.searchByTitle(ctx, title, q.Author)
		if err != nil {
			return SearchResult{}, err
		}
		items = found
	}

	books := rank(items, title, q.Author, isbn)
	if len(books) > q.Limit {
		books = books[:q.Limit]
	}
	partial := s.enrichAll(ctx, books)
	return SearchResult{Matches: books, Partial: partial}, nil
}

// searchByTitle tries the most precise query first and loosens it until something is found:
// title with the author's surname, the title alone, then the title without its subtitle.
func (s *nbSource) searchByTitle(ctx context.Context, title, author string) ([]nbItem, error) {
	surname := authorSurname(author)
	main := mainTitle(title)
	var queries []string
	add := func(t, a string) {
		q := `title:"` + escapeQuery(t) + `"`
		if a != "" {
			q += ` AND namecreators:"` + escapeQuery(a) + `"`
		}
		for _, existing := range queries {
			if existing == q {
				return
			}
		}
		queries = append(queries, q)
	}
	if surname != "" {
		add(title, surname)
	}
	add(title, "")
	if main != title {
		if surname != "" {
			add(main, surname)
		}
		add(main, "")
	}
	for _, q := range queries {
		items, err := s.searchNB(ctx, q)
		if err != nil {
			return nil, err
		}
		if len(items) > 0 {
			return items, nil
		}
	}
	return nil, nil
}

func (s *nbSource) Lookup(ctx context.Context, id string) (*BookMetadata, error) {
	if !nbID.MatchString(id) {
		return nil, nil
	}
	var item nbItem
	found, err := s.getJSON(ctx, s.cfg.NBAPI+"/items/"+id+"?expand=metadata", &item, true)
	if err != nil {
		return nil, err
	}
	if !found || item.ID == "" {
		return nil, nil
	}
	book := toBook(item, "")
	if s.cfg.Enrich {
		// A lookup is still worth answering without a description, so a contents failure is only logged.
		if err := s.enrich(ctx, &book); err != nil {
			log.Printf("contents lookup failed: %v", err)
		}
	}
	return &book, nil
}

func (s *nbSource) searchNB(ctx context.Context, query string) ([]nbItem, error) {
	params := url.Values{}
	params.Set("q", query)
	params.Set("filter", "mediatype:bøker")
	params.Set("size", strconv.Itoa(nbPageSize))
	params.Set("expand", "metadata")
	var page nbSearchPage
	if _, err := s.getJSON(ctx, s.cfg.NBAPI+"/items?"+params.Encode(), &page, true); err != nil {
		return nil, err
	}
	return page.Embedded.Items, nil
}

// enrichAll adds publisher descriptions and covers to the books in place. It reports whether any
// lookup failed for a reason other than "no description for this ISBN".
func (s *nbSource) enrichAll(ctx context.Context, books []BookMetadata) (partial bool) {
	if !s.cfg.Enrich || len(books) == 0 {
		return false
	}
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		slots  = make(chan struct{}, enrichConcurrency)
		failed bool
	)
	for i := range books {
		if books[i].ISBN13 == "" {
			continue
		}
		wg.Add(1)
		go func(book *BookMetadata) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			if err := s.enrich(ctx, book); err != nil {
				log.Printf("contents lookup failed: %v", err)
				mu.Lock()
				failed = true
				mu.Unlock()
			}
		}(&books[i])
	}
	wg.Wait()
	return failed
}

// enrich fills the description and replaces the cover with the publisher's, when the contents API
// has the book's ISBN.
func (s *nbSource) enrich(ctx context.Context, book *BookMetadata) error {
	if book.ISBN13 == "" {
		return nil
	}
	var c contentsRecord
	found, err := s.getJSON(ctx, s.cfg.ContentsAPI+"?isbn="+url.QueryEscape(book.ISBN13), &c, false)
	if err != nil || !found {
		return err
	}
	applyContents(book, c)
	book.Cover = s.chooseCover(ctx, c, book.Cover)
	return nil
}

// chooseCover picks a cover BookOrbit can use. BookOrbit refuses a cover whose Content-Type is not
// image/*, and the contents service serves some originals as application/octet-stream. So: the
// publisher's original when it is served as an image, else NB's scan (about 1200 pixels tall),
// else the publisher's small "large" cover when that is served as an image, else nothing.
func (s *nbSource) chooseCover(ctx context.Context, c contentsRecord, scan string) string {
	original, large := publisherCovers(c, s.cfg.CoverBase)
	if original != "" && s.servedAsImage(ctx, original) {
		return original
	}
	if scan != "" {
		return scan
	}
	if large != "" && s.servedAsImage(ctx, large) {
		return large
	}
	return ""
}

// servedAsImage asks with HEAD whether url answers 200 with an image Content-Type. Any failure
// counts as no.
func (s *nbSource) servedAsImage(ctx context.Context, url string) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", s.cfg.UserAgent)
	res, err := s.client.Do(req)
	if err != nil {
		return false
	}
	res.Body.Close()
	contentType, _, _ := strings.Cut(res.Header.Get("Content-Type"), ";")
	return res.StatusCode == http.StatusOK && strings.HasPrefix(strings.ToLower(strings.TrimSpace(contentType)), "image/")
}

// getJSON fetches url into out. It answers found=false for a 404, a RateLimitedError for a 429 and
// an error for anything else that is not a 200. paced calls wait their turn with the NB pacer.
func (s *nbSource) getJSON(ctx context.Context, url string, out any, paced bool) (found bool, err error) {
	if paced {
		if err := s.pacer.wait(ctx); err != nil {
			return false, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", s.cfg.UserAgent)
	req.Header.Set("Accept", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return false, stripURL(err)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound:
		return false, nil
	case res.StatusCode == http.StatusTooManyRequests:
		retry, err := strconv.Atoi(res.Header.Get("Retry-After"))
		if err != nil || retry <= 0 {
			retry = 30
		}
		return false, &RateLimitedError{RetryAfterSeconds: retry}
	case res.StatusCode != http.StatusOK:
		return false, fmt.Errorf("%s answered %d", req.URL.Host, res.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(out); err != nil {
		return false, fmt.Errorf("%s: bad JSON: %w", req.URL.Host, err)
	}
	return true, nil
}

// stripURL drops the request URL from a transport error, so the log never shows what was searched.
func stripURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return fmt.Errorf("%s: %w", urlErr.Op, urlErr.Err)
	}
	return err
}

// pacer spaces calls to NB at least interval apart, whatever BookOrbit asks for: several BookOrbit
// servers may share one provider.
type pacer struct {
	mu       sync.Mutex
	next     time.Time
	interval time.Duration
}

func (p *pacer) wait(ctx context.Context) error {
	p.mu.Lock()
	now := time.Now()
	slot := p.next
	if slot.Before(now) {
		slot = now
	}
	if slot.Sub(now) > maxQueueWait {
		p.mu.Unlock()
		return &RateLimitedError{RetryAfterSeconds: int(maxQueueWait / time.Second)}
	}
	p.next = slot.Add(p.interval)
	p.mu.Unlock()

	delay := time.Until(slot)
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// rank maps NB items to books, best first: the asked-for title, then the asked-for author, then
// editions in Norwegian, then editions with an ISBN and a cover, then the newest. NB's own order
// breaks ties. When an author was asked for, editions that do not credit them are left out: a
// wrong book is worse than none, since BookOrbit may apply the first match on its own.
func rank(items []nbItem, title, author, isbn string) []BookMetadata {
	type scored struct {
		book  BookMetadata
		score int
		year  int
	}
	wantTitle := fold(title)
	wantMain := fold(mainTitle(title))
	wantSurname := fold(authorSurname(author))
	var list []scored
	seen := map[string]bool{}
	for _, item := range items {
		if seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		// An ISBN names the edition exactly, so the author check is only for title searches.
		if wantSurname != "" && !item.hasISBN(isbn) && !creditsAuthor(item.Metadata, wantSurname) {
			continue
		}
		book := toBook(item, isbn)
		if book.ProviderID == "" || book.Title == "" {
			continue
		}
		score := 0
		got := fold(book.Title)
		full := fold(strings.TrimSpace(book.Title + " " + book.Subtitle))
		switch {
		case wantTitle == "":
		case got == wantTitle || full == wantTitle:
			score += 8
		case got == wantMain:
			score += 6
		case strings.HasPrefix(got, wantMain):
			score += 2
		}
		if wantSurname != "" {
			for _, name := range book.Authors {
				if strings.Contains(fold(name), wantSurname) {
					score += 4
					break
				}
			}
		}
		if isNorwegian(item.Metadata) {
			score += 3
		}
		if book.ISBN13 != "" {
			score += 2
		}
		if book.Cover != "" {
			score++
		}
		year, _ := strconv.Atoi(book.PublishedYear)
		list = append(list, scored{book, score, year})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		return list[i].year > list[j].year
	})
	books := make([]BookMetadata, len(list))
	for i, s := range list {
		books[i] = s.book
	}
	return books
}

// escapeQuery makes user text safe inside a quoted NB (Lucene-style) phrase.
func escapeQuery(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}
