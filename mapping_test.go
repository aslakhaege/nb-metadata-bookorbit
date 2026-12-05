package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestPersonName(t *testing.T) {
	cases := map[string]string{
		"Nesbø, Jo":                       "Jo Nesbø",
		"Rowling, J.K. (Joanne Kathleen)": "J.K. Rowling",
		"Rowling, J.K.":                   "J.K. Rowling",
		"Ibsen, Henrik, 1828-1906":        "Henrik Ibsen",
		"Nesbø, Jo, 1960-":                "Jo Nesbø",
		"Electronic Arts Inc.":            "Electronic Arts Inc.",
		"Goethe, [Johann Wolfgang von]":   "Johann Wolfgang von Goethe",
	}
	for in, want := range cases {
		if got := personName(in); got != want {
			t.Errorf("personName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeISBN(t *testing.T) {
	cases := map[string]string{
		"9788203195013":     "9788203195013",
		"978-82-03-19501-3": "9788203195013",
		"8203195016":        "9788203195013",
		"82-03-19501-6":     "9788203195013",
		"9788203195014":     "",
		"Hodejegerne":       "",
		"":                  "",
		"080442957X":        "9780804429573",
	}
	for in, want := range cases {
		if got := normalizeISBN(in); got != want {
			t.Errorf("normalizeISBN(%q) = %q, want %q", in, got, want)
		}
	}
	if got := isbn13to10("9788203195013"); got != "8203195016" {
		t.Errorf("isbn13to10 = %q", got)
	}
	if got := isbn13to10("9791234567896"); got != "" {
		t.Errorf("979 ISBNs have no 10-digit form, got %q", got)
	}
}

func TestTitleOf(t *testing.T) {
	var m nbMetadata
	m.Title = "Minnesota : roman"
	if title, sub := titleOf(m); title != "Minnesota" || sub != "" {
		t.Errorf("genre label kept as subtitle: %q / %q", title, sub)
	}
	m.Title = "Den  unge Werthers lidelser"
	m.TitleInfos = append(m.TitleInfos, struct {
		Title    string `json:"title"`
		SubTitle string `json:"subTitle"`
		Type     string `json:"type"`
	}{Title: "unge Werthers lidelser"})
	if title, _ := titleOf(m); title != "Den unge Werthers lidelser" {
		t.Errorf("leading article lost: %q", title)
	}
	m.Title = "Kniv : en Harry Hole-thriller / Jo Nesbø"
	if title, sub := titleOf(m); title != "Kniv" || sub != "en Harry Hole-thriller" {
		t.Errorf("got %q / %q", title, sub)
	}
}

func TestAuthorSurnameAndMainTitle(t *testing.T) {
	for in, want := range map[string]string{"Jo Nesbø": "Nesbø", "Nesbø, Jo": "Nesbø", "J.K. Rowling": "Rowling", "Anne B. Ragde & Jo Nesbø": "Ragde", "": ""} {
		if got := authorSurname(in); got != want {
			t.Errorf("authorSurname(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"Minnesota: roman": "Minnesota", "Kniv - en thriller": "Kniv", "Blodmåne": "Blodmåne"} {
		if got := mainTitle(in); got != want {
			t.Errorf("mainTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSeriesLeavesImprintsOut(t *testing.T) {
	cases := []struct{ series, publisher, want string }{
		{"Harry Hole", "Aschehoug", "Harry Hole"},
		{"Harry Hole Norsk", "Aschehoug", "Harry Hole"},
		{"Aschehoug krim", "Aschehoug", ""},
		{"Damm pocket", "Damm", ""},
		{"Damms utvalgte", "Damm", ""},
		{"Bokklubbens barnebibliotek", "De norske bokklubbene", ""},
		{"Harry Potter", "Cappelen Damm", "Harry Potter"},
	}
	for _, c := range cases {
		var m nbMetadata
		m.Series = []string{c.series}
		m.OriginInfo.Publisher = c.publisher
		if got := seriesOf(m); got != c.want {
			t.Errorf("seriesOf(%q, %q) = %q, want %q", c.series, c.publisher, got, c.want)
		}
	}
}

func TestCleanDescription(t *testing.T) {
	in := "<p>Første avsnitt &amp; mer.</p><p>Andre<br/>linje</p>\\n"
	want := "Første avsnitt & mer.\n\nAndre\nlinje"
	if got := cleanDescription(in); got != want {
		t.Errorf("cleanDescription = %q, want %q", got, want)
	}
}

func TestYearAndLanguage(t *testing.T) {
	for in, want := range map[string]string{"2010": "2010", "2010-05-01": "2010", "[1880]": "", "1381": "", "": ""} {
		if got := yearOf(in); got != want {
			t.Errorf("yearOf(%q) = %q, want %q", in, got, want)
		}
	}
	var m nbMetadata
	m.Languages = []struct {
		Code string `json:"code"`
	}{{"nno"}, {"nob"}}
	if got := languageOf(m); got != "nn" {
		t.Errorf("languageOf = %q", got)
	}
	m.Languages[0].Code = "cze"
	if got := languageOf(m); got != "" {
		t.Errorf("a Czech edition answered language %q", got)
	}
}

func TestToBookFromSavedRecord(t *testing.T) {
	data, err := os.ReadFile("testdata/search-title-minnesota-nesbo.json")
	if err != nil {
		t.Fatal(err)
	}
	var page nbSearchPage
	if err := json.Unmarshal(data, &page); err != nil {
		t.Fatal(err)
	}
	book := toBook(page.Embedded.Items[0], "")
	if book.Title != "Minnesota" || book.Subtitle != "" || strings.Join(book.Authors, "|") != "Jo Nesbø" ||
		book.PublishedYear != "2025" || book.ISBN13 != "9788203450815" || book.MediaType != "book" {
		t.Fatalf("book = %+v", book)
	}
	if !strings.HasSuffix(book.Cover, "/full/,1200/0/native.jpg") {
		t.Fatalf("cover = %q", book.Cover)
	}
}

func TestFlexIntReadsNumbersAndStrings(t *testing.T) {
	var v struct{ N, S, Bad flexInt }
	if err := json.Unmarshal([]byte(`{"N":245,"S":"312","Bad":"ca. 300"}`), &v); err != nil {
		t.Fatal(err)
	}
	if v.N != 245 || v.S != 312 || v.Bad != 0 {
		t.Fatalf("got %+v", v)
	}
}
