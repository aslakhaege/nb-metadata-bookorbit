package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

// fakeUpstream serves the saved NB and contents answers in testdata/, by query.
type fakeUpstream struct {
	mu        sync.Mutex
	queries   []string
	nbStatus  int // when set, every NB call answers this status
	conStatus int // when set, every contents call answers this status
	// coverTypes is the Content-Type each cover size ("original", "large") is served with;
	// image/jpg when unset. "missing" answers 404.
	coverTypes map[string]string
	base       string // the fake server's URL, set by start
}

var searchFixtures = map[string]string{
	`isbn:9788203195013`:                                                "search-isbn-9788203195013",
	`title:"Blodmåne" AND namecreators:"Nesbø"`:                         "search-title-blodmane-nesbo",
	`title:"Minnesota" AND namecreators:"Nesbø"`:                        "search-title-minnesota-nesbo",
	`title:"Harry Potter og de vises stein" AND namecreators:"Rowling"`: "search-title-harry-potter-rowling",
	`title:"Doppler" AND namecreators:"Loe"`:                            "search-title-doppler-loe",
	`title:"Den unge Werthers lidelser" AND namecreators:"Goethe"`:      "search-title-werther-goethe",
	`title:"Hanna"`: "search-title-hanna",
}

func (f *fakeUpstream) asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.queries...)
}

func (f *fakeUpstream) start(t *testing.T) *nbSource {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /catalog/v1/items", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		f.mu.Lock()
		f.queries = append(f.queries, q)
		f.mu.Unlock()
		if f.upstreamFailure(w, f.nbStatus) {
			return
		}
		if r.URL.Query().Get("expand") != "metadata" || r.URL.Query().Get("filter") != "mediatype:bøker" {
			t.Errorf("search without expand=metadata and the book filter: %s", r.URL.RawQuery)
		}
		name, ok := searchFixtures[q]
		if !ok {
			name = "search-empty"
		}
		serveFixture(t, w, name)
	})
	mux.HandleFunc("GET /catalog/v1/items/{id}", func(w http.ResponseWriter, r *http.Request) {
		if f.upstreamFailure(w, f.nbStatus) {
			return
		}
		serveFixture(t, w, "item-"+r.PathValue("id"))
	})
	mux.HandleFunc("GET /contents", func(w http.ResponseWriter, r *http.Request) {
		if f.upstreamFailure(w, f.conStatus) {
			return
		}
		serveFixture(t, w, "contents-"+r.URL.Query().Get("isbn"))
	})
	mux.HandleFunc("HEAD /files/images/{size}/", func(w http.ResponseWriter, r *http.Request) {
		contentType := f.coverTypes[r.PathValue("size")]
		switch contentType {
		case "missing":
			w.WriteHeader(http.StatusNotFound)
			return
		case "":
			contentType = "image/jpg"
		}
		w.Header().Set("Content-Type", contentType)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	f.base = server.URL + "/"
	return newNBSource(sourceConfig{
		NBAPI:       server.URL + "/catalog/v1",
		ContentsAPI: server.URL + "/contents",
		CoverBase:   f.base,
		UserAgent:   "test",
		Enrich:      true,
	})
}

func (f *fakeUpstream) upstreamFailure(w http.ResponseWriter, status int) bool {
	if status == 0 {
		return false
	}
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "42")
	}
	w.WriteHeader(status)
	return true
}

func serveFixture(t *testing.T, w http.ResponseWriter, name string) {
	data, err := os.ReadFile("testdata/" + name + ".json")
	if errors.Is(err, os.ErrNotExist) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"status":404,"error":"Not Found"}`))
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func TestSearchByISBNFindsTheEditionWithItsDescription(t *testing.T) {
	upstream := &fakeUpstream{}
	source := upstream.start(t)
	result, err := source.Search(context.Background(), Query{ISBN: "978-82-03-19501-3", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Matches) != 1 || result.Partial {
		t.Fatalf("result = %+v", result)
	}
	book := result.Matches[0]
	if book.ProviderID != "4cf25dab00f8c38d0548645ae65e0f6a" || book.Title != "Hodejegerne" ||
		strings.Join(book.Authors, "|") != "Jo Nesbø" || book.Publisher != "Aschehoug" ||
		book.PublishedYear != "2010" || book.ISBN13 != "9788203195013" || book.ISBN10 != "8203195016" ||
		book.LanguageCode != "no" || book.Pages != 245 {
		t.Fatalf("book = %+v", book)
	}
	if !strings.HasPrefix(book.Description, "Roger Brown er Norges mest vellykkede hodejeger.") {
		t.Fatalf("description = %q", book.Description)
	}
	if book.Cover != upstream.base+"files/images/original/3/1/9788203195013.jpg" {
		t.Fatalf("cover = %q", book.Cover)
	}
}

// BookOrbit refuses a cover not served as image/*, and the contents service serves some originals
// as application/octet-stream.
func TestACoverNotServedAsAnImageIsPassedOver(t *testing.T) {
	const isbn = "9788203195013"
	search := func(t *testing.T, coverTypes map[string]string) (cover, base string) {
		upstream := &fakeUpstream{coverTypes: coverTypes}
		source := upstream.start(t)
		result, err := source.Search(context.Background(), Query{ISBN: isbn, Limit: 5})
		if err != nil || len(result.Matches) != 1 {
			t.Fatalf("result = %+v, err = %v", result, err)
		}
		return result.Matches[0].Cover, upstream.base
	}

	t.Run("an original served as octet-stream gives way to NB's scan", func(t *testing.T) {
		cover, _ := search(t, map[string]string{"original": "application/octet-stream"})
		if !strings.HasPrefix(cover, "https://www.nb.no/services/image/resolver/") {
			t.Fatalf("cover = %q", cover)
		}
	})
	t.Run("a missing original gives way to NB's scan", func(t *testing.T) {
		cover, _ := search(t, map[string]string{"original": "missing"})
		if !strings.HasPrefix(cover, "https://www.nb.no/services/image/resolver/") {
			t.Fatalf("cover = %q", cover)
		}
	})
	t.Run("a Content-Type with parameters still counts as an image", func(t *testing.T) {
		cover, base := search(t, map[string]string{"original": "Image/JPEG; charset=binary"})
		if cover != base+"files/images/original/3/1/"+isbn+".jpg" {
			t.Fatalf("cover = %q", cover)
		}
	})
}

func TestChooseCoverWithoutAScan(t *testing.T) {
	record := contentsRecord{
		ImageOriginal: "files/images/original/3/1/9788203195013.jpg",
		ImageLarge:    "files/images/large/3/1/9788203195013.jpg",
	}
	for _, tc := range []struct {
		name       string
		coverTypes map[string]string
		want       string // relative to the fake server; "" for no cover
	}{
		{"the large cover when the original is not an image", map[string]string{"original": "application/octet-stream"}, "files/images/large/3/1/9788203195013.jpg"},
		{"nothing when neither is an image", map[string]string{"original": "application/octet-stream", "large": "text/html"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &fakeUpstream{coverTypes: tc.coverTypes}
			source := upstream.start(t)
			want := ""
			if tc.want != "" {
				want = upstream.base + tc.want
			}
			if got := source.chooseCover(context.Background(), record, ""); got != want {
				t.Fatalf("cover = %q, want %q", got, want)
			}
		})
	}
}

func TestAnISBNTypedAsTheQueryIsSearchedAsAnISBN(t *testing.T) {
	fake := &fakeUpstream{}
	result, err := fake.start(t).Search(context.Background(), Query{Title: "9788203195013", Limit: 5})
	if err != nil || len(result.Matches) != 1 {
		t.Fatalf("result = %+v, err %v", result, err)
	}
	if got := fake.asked(); len(got) != 1 || got[0] != "isbn:9788203195013" {
		t.Fatalf("asked %q", got)
	}
}

func TestSearchByTitleAndAuthorPutsTheTitleFirstAndLeavesTranslatorsOut(t *testing.T) {
	source := (&fakeUpstream{}).start(t)
	result, err := source.Search(context.Background(), Query{Title: "Harry Potter og de vises stein", Author: "J.K. Rowling", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Matches) != 5 {
		t.Fatalf("%d matches", len(result.Matches))
	}
	first := result.Matches[0]
	if first.Title != "Harry Potter og de vises stein" || first.ISBN13 == "" {
		t.Fatalf("first = %+v", first)
	}
	for _, book := range result.Matches {
		if strings.Join(book.Authors, "|") != "J.K. Rowling" {
			t.Fatalf("authors = %q", book.Authors)
		}
		for _, s := range book.Series {
			if s.Series != "Harry Potter" {
				t.Fatalf("imprint offered as a series: %q", s.Series)
			}
		}
	}
	// The newest edition with an ISBN, a cover and a description comes first.
	if first.PublishedYear != "2016" && first.PublishedYear != "2015" && first.PublishedYear != "2014" {
		t.Fatalf("first edition is from %s", first.PublishedYear)
	}
}

func TestSearchFallsBackToTheTitleWithoutItsSubtitle(t *testing.T) {
	fake := &fakeUpstream{}
	result, err := fake.start(t).Search(context.Background(), Query{Title: "Minnesota: roman", Author: "Jo Nesbø", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`title:"Minnesota: roman" AND namecreators:"Nesbø"`,
		`title:"Minnesota: roman"`,
		`title:"Minnesota" AND namecreators:"Nesbø"`,
	}
	if got := fake.asked(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("asked\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(result.Matches) == 0 || result.Matches[0].Title != "Minnesota" || result.Matches[0].Subtitle != "" {
		t.Fatalf("matches = %+v", result.Matches)
	}
}

func TestSearchWithNothingFoundIsEmpty(t *testing.T) {
	result, err := (&fakeUpstream{}).start(t).Search(context.Background(), Query{Title: "zzqx", Limit: 5})
	if err != nil || len(result.Matches) != 0 {
		t.Fatalf("result = %+v, err %v", result, err)
	}
}

func TestAudiobookSearchesAnswerNothingWithoutAskingNB(t *testing.T) {
	fake := &fakeUpstream{}
	result, err := fake.start(t).Search(context.Background(), Query{Title: "Blodmåne", MediaType: "audiobook", Limit: 5})
	if err != nil || len(result.Matches) != 0 || len(fake.asked()) != 0 {
		t.Fatalf("result = %+v, err %v, asked %q", result, err, fake.asked())
	}
}

func TestLookupReadsTheRecord(t *testing.T) {
	book, err := (&fakeUpstream{}).start(t).Lookup(context.Background(), "4cf25dab00f8c38d0548645ae65e0f6a")
	if err != nil || book == nil {
		t.Fatalf("book = %+v, err %v", book, err)
	}
	if book.Title != "Hodejegerne" || book.Description == "" || book.URL != "https://www.nb.no/items/4cf25dab00f8c38d0548645ae65e0f6a" {
		t.Fatalf("book = %+v", book)
	}
}

func TestLookupAnswersNilForUnknownAndMalformedIDs(t *testing.T) {
	fake := &fakeUpstream{}
	source := fake.start(t)
	for _, id := range []string{"00000000000000000000000000000000", "../items", "nope"} {
		book, err := source.Lookup(context.Background(), id)
		if err != nil || book != nil {
			t.Fatalf("%s: book = %+v, err %v", id, book, err)
		}
	}
}

func TestLookupStillAnswersWhenDescriptionsFail(t *testing.T) {
	book, err := (&fakeUpstream{conStatus: http.StatusInternalServerError}).start(t).Lookup(context.Background(), "4cf25dab00f8c38d0548645ae65e0f6a")
	if err != nil || book == nil || book.Description != "" {
		t.Fatalf("book = %+v, err %v", book, err)
	}
	if !strings.HasPrefix(book.Cover, "https://www.nb.no/services/image/resolver/") {
		t.Fatalf("cover = %q", book.Cover)
	}
}

func TestADescriptionFailureMakesTheSearchPartial(t *testing.T) {
	result, err := (&fakeUpstream{conStatus: http.StatusBadGateway}).start(t).Search(context.Background(), Query{ISBN: "9788203195013", Limit: 5})
	if err != nil || len(result.Matches) != 1 || !result.Partial {
		t.Fatalf("result = %+v, err %v", result, err)
	}
}

func TestNBThrottlingAndFailures(t *testing.T) {
	_, err := (&fakeUpstream{nbStatus: http.StatusTooManyRequests}).start(t).Search(context.Background(), Query{Title: "x", Limit: 5})
	var limited *RateLimitedError
	if !errors.As(err, &limited) || limited.RetryAfterSeconds != 42 {
		t.Fatalf("err = %v", err)
	}
	_, err = (&fakeUpstream{nbStatus: http.StatusInternalServerError}).start(t).Search(context.Background(), Query{Title: "x", Limit: 5})
	if err == nil || errors.As(err, &limited) {
		t.Fatalf("err = %v", err)
	}
	_, err = (&fakeUpstream{nbStatus: http.StatusServiceUnavailable}).start(t).Lookup(context.Background(), "4cf25dab00f8c38d0548645ae65e0f6a")
	if err == nil {
		t.Fatal("lookup hid an NB failure")
	}
}

func TestPacerTurnsALongQueueIntoA429(t *testing.T) {
	p := &pacer{interval: maxQueueWait}
	if err := p.wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("second call: %v", err)
	}
	var limited *RateLimitedError
	if err := p.wait(context.Background()); !errors.As(err, &limited) {
		t.Fatalf("third call: %v", err)
	}
}

func TestNorwegianEditionsComeBeforeTranslations(t *testing.T) {
	result, err := (&fakeUpstream{}).start(t).Search(context.Background(), Query{Title: "Doppler", Author: "Erlend Loe", Limit: 5})
	if err != nil || len(result.Matches) == 0 {
		t.Fatalf("result = %+v, err %v", result, err)
	}
	first := result.Matches[0]
	if first.LanguageCode != "no" || !strings.HasPrefix(first.ISBN13, "97882") {
		t.Fatalf("first = %s %s %s", first.Title, first.LanguageCode, first.ISBN13)
	}
	for _, book := range result.Matches {
		if strings.HasPrefix(book.ISBN13, "978807") && book.LanguageCode == "no" {
			t.Fatalf("the Czech edition is labelled Norwegian: %+v", book)
		}
	}
}

func TestATitleWithALeadingArticleMatchesExactly(t *testing.T) {
	result, err := (&fakeUpstream{}).start(t).Search(context.Background(), Query{Title: "Den unge Werthers lidelser", Author: "Goethe", Limit: 5})
	if err != nil || len(result.Matches) == 0 {
		t.Fatalf("result = %+v, err %v", result, err)
	}
	if got := result.Matches[0].Title; got != "Den unge Werthers lidelser" {
		t.Fatalf("first title = %q", got)
	}
	if last := result.Matches[len(result.Matches)-1]; !strings.HasPrefix(last.Title, "Werther") {
		t.Fatalf("the opera libretto is not last: %q", last.Title)
	}
}

func TestABookByAnotherAuthorIsNeverOffered(t *testing.T) {
	fake := &fakeUpstream{}
	result, err := fake.start(t).Search(context.Background(), Query{Title: "Hanna", Author: "Anne B. Ragde", Limit: 5})
	if err != nil || len(result.Matches) != 0 {
		t.Fatalf("offered %+v, err %v", result.Matches, err)
	}
	if got := fake.asked(); len(got) != 2 || got[1] != `title:"Hanna"` {
		t.Fatalf("asked %q", got)
	}
	// Without an author, the title alone decides.
	result, err = fake.start(t).Search(context.Background(), Query{Title: "Hanna", Limit: 5})
	if err != nil || len(result.Matches) == 0 || result.Matches[0].Title != "Hanna" {
		t.Fatalf("result = %+v, err %v", result, err)
	}
}
