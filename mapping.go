package main

import (
	"encoding/json"
	"html"
	"regexp"
	"strconv"
	"strings"
)

// The parts of an NB catalogue answer the provider reads; the JSON decoder skips the rest.
type nbSearchPage struct {
	Embedded struct {
		Items []nbItem `json:"items"`
	} `json:"_embedded"`
}

type nbItem struct {
	ID    string `json:"id"`
	Links struct {
		ThumbnailCustom nbLink `json:"thumbnail_custom"`
		ThumbnailLarge  nbLink `json:"thumbnail_large"`
	} `json:"_links"`
	Metadata nbMetadata `json:"metadata"`
}

type nbLink struct {
	Href string `json:"href"`
}

type nbMetadata struct {
	Identifiers struct {
		ISBN13 []string `json:"isbn13"`
		ISBN10 []string `json:"isbn10"`
	} `json:"identifiers"`
	Title      string `json:"title"`
	TitleInfos []struct {
		Title    string `json:"title"`
		SubTitle string `json:"subTitle"`
		Type     string `json:"type"`
	} `json:"titleInfos"`
	People     []nbPerson `json:"people"`
	Creators   []string   `json:"creators"`
	OriginInfo struct {
		Publisher string `json:"publisher"`
		Issued    string `json:"issued"`
	} `json:"originInfo"`
	Languages []struct {
		Code string `json:"code"`
	} `json:"languages"`
	PageCount flexInt  `json:"pageCount"`
	Series    []string `json:"series"`
	Subject   struct {
		Genres []string `json:"genres"`
	} `json:"subject"`
}

type nbPerson struct {
	Name  string `json:"name"`
	Usage string `json:"usage"`
	Roles []struct {
		Name string `json:"name"`
	} `json:"roles"`
}

// contentsRecord is Sikt's publisher-description record for one ISBN, mostly from Bokbasen.
type contentsRecord struct {
	DescriptionShort string `json:"descriptionShort"`
	DescriptionLong  string `json:"descriptionLong"`
	ImageLarge       string `json:"imageLarge"`
	ImageOriginal    string `json:"imageOriginal"`
}

// flexInt reads a number that some records give as a string.
type flexInt int

func (n *flexInt) UnmarshalJSON(data []byte) error {
	var number json.Number
	if err := json.Unmarshal(data, &number); err != nil {
		var text string
		if json.Unmarshal(data, &text) != nil {
			return nil
		}
		number = json.Number(strings.TrimSpace(text))
	}
	if v, err := strconv.Atoi(number.String()); err == nil && v > 0 {
		*n = flexInt(v)
	}
	return nil
}

// toBook maps one NB record to a book. preferISBN is the ISBN that was searched for, used when the
// record lists several.
func toBook(item nbItem, preferISBN string) BookMetadata {
	m := item.Metadata
	title, subtitle := titleOf(m)
	book := BookMetadata{
		ProviderID:   item.ID,
		MediaType:    "book",
		Title:        title,
		Subtitle:     subtitle,
		Authors:      authorsOf(m),
		Publisher:    strings.TrimSpace(m.OriginInfo.Publisher),
		LanguageCode: languageOf(m),
		Pages:        int(m.PageCount),
		Genres:       genresOf(m),
		Cover:        coverOf(item),
		URL:          "https://www.nb.no/items/" + item.ID,
	}
	if year := yearOf(m.OriginInfo.Issued); year != "" {
		book.PublishedYear = year
	}
	if item.hasISBN(preferISBN) {
		book.ISBN13 = preferISBN
	} else {
		book.ISBN13 = firstISBN(m)
	}
	book.ISBN10 = isbn13to10(book.ISBN13)
	if series := seriesOf(m); series != "" {
		book.Series = []Series{{Series: series}}
	}
	return book
}

// applyContents adds the publisher's description. The cover is chosen by nbSource.chooseCover,
// since that has to ask the server how each candidate is served.
func applyContents(book *BookMetadata, c contentsRecord) {
	description := cleanDescription(c.DescriptionLong)
	if description == "" {
		description = cleanDescription(c.DescriptionShort)
	}
	if description != "" {
		book.Description = description
	}
}

// publisherCovers answers the contents service's original cover (often around 1500×2400) and its
// large one (about 290×450) as full URLs, "" where the record has none.
func publisherCovers(c contentsRecord, coverBase string) (original, large string) {
	full := func(path string) string {
		if path == "" || coverBase == "" {
			return ""
		}
		return coverBase + strings.TrimLeft(path, "/")
	}
	return full(c.ImageOriginal), full(c.ImageLarge)
}

func (item nbItem) hasISBN(isbn string) bool {
	if isbn == "" {
		return false
	}
	for _, raw := range append(append([]string{}, item.Metadata.Identifiers.ISBN13...), item.Metadata.Identifiers.ISBN10...) {
		if normalizeISBN(raw) == isbn {
			return true
		}
	}
	return false
}

func firstISBN(m nbMetadata) string {
	for _, raw := range append(append([]string{}, m.Identifiers.ISBN13...), m.Identifiers.ISBN10...) {
		if isbn := normalizeISBN(raw); isbn != "" {
			return isbn
		}
	}
	return ""
}

// Subtitles that only say what kind of book it is: "Minnesota : roman".
var genreSubtitles = map[string]bool{
	"roman": true, "romaner": true, "kriminalroman": true, "krimroman": true, "krim": true,
	"thriller": true, "noveller": true, "novelle": true, "dikt": true, "fortellinger": true,
	"fortelling": true, "skuespill": true, "essays": true, "essay": true, "en roman": true,
	"ein roman": true, "roman for ungdom": true,
}

// titleOf reads the title from the record's display title. titleInfos is only a fallback, because it
// leaves out a leading article: "Den unge Werthers lidelser" is stored there as "unge Werthers lidelser".
func titleOf(m nbMetadata) (title, subtitle string) {
	title = strings.Join(strings.Fields(m.Title), " ")
	if title != "" {
		if i := strings.Index(title, " : "); i >= 0 {
			title, subtitle = title[:i], title[i+3:]
		}
	} else {
		for _, info := range m.TitleInfos {
			if info.Type == "" && strings.TrimSpace(info.Title) != "" {
				title, subtitle = info.Title, info.SubTitle
				break
			}
		}
	}
	title, subtitle = cleanTitle(title), cleanTitle(subtitle)
	if genreSubtitles[strings.ToLower(subtitle)] {
		subtitle = ""
	}
	return title, subtitle
}

// cleanTitle drops what library records keep around a title: a statement of responsibility after
// " / " and trailing ISBD punctuation.
func cleanTitle(s string) string {
	if i := strings.Index(s, " / "); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(strings.TrimRight(strings.TrimSpace(s), " /:;,."))
}

// authorsOf answers the people credited as author or originator. Translators, illustrators and
// editors are left out, unless nobody else is credited.
func authorsOf(m nbMetadata) []string {
	var authors, unroled []string
	for _, p := range m.People {
		if len(p.Roles) == 0 {
			unroled = append(unroled, p.Name)
			continue
		}
		for _, role := range p.Roles {
			if authorRoles[role.Name] {
				authors = append(authors, p.Name)
				break
			}
		}
	}
	if len(authors) == 0 {
		authors = unroled
	}
	if len(authors) == 0 && len(m.People) == 0 {
		authors = m.Creators
	}
	var out []string
	seen := map[string]bool{}
	for _, raw := range authors {
		name := personName(raw)
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// Role codes NB uses for the author of the work. Everything else, such as translators ("trl",
// "overs"), editors ("edt", "red") and illustrators ("ill"), is left out.
var authorRoles = map[string]bool{"cre": true, "aut": true, "creator": true, "author": true}

// creditsAuthor reports whether anyone credited on the record, in any role, has the surname.
func creditsAuthor(m nbMetadata, surname string) bool {
	want := fold(surname)
	names := append([]string{}, m.Creators...)
	for _, p := range m.People {
		names = append(names, p.Name)
	}
	for _, name := range names {
		if strings.Contains(fold(name), want) {
			return true
		}
	}
	return false
}

var (
	parenthetical = regexp.MustCompile(`\s*\([^)]*\)`)
	lifeDates     = regexp.MustCompile(`,?\s*\d{3,4}\s*-\s*(\d{3,4})?\s*$`)
)

// personName turns "Rowling, J.K. (Joanne Kathleen), 1965-" into "J.K. Rowling".
func personName(raw string) string {
	name := parenthetical.ReplaceAllString(raw, "")
	name = strings.NewReplacer("[", "", "]", "").Replace(name)
	name = strings.TrimSpace(lifeDates.ReplaceAllString(name, ""))
	name = strings.TrimRight(name, " ,")
	if last, first, ok := strings.Cut(name, ", "); ok && !strings.Contains(first, ",") {
		name = strings.TrimSpace(first) + " " + strings.TrimSpace(last)
	}
	return name
}

func yearOf(issued string) string {
	issued = strings.TrimSpace(issued)
	if len(issued) < 4 {
		return ""
	}
	year, err := strconv.Atoi(issued[:4])
	if err != nil || year < 1450 || year > 2100 {
		return ""
	}
	return issued[:4]
}

// ISO 639-2 codes NB uses, mapped to the ISO 639-1 codes BookOrbit reads.
var languageCodes = map[string]string{
	"nob": "no", "nno": "nn", "nor": "no", "eng": "en", "swe": "sv", "dan": "da", "ger": "de",
	"deu": "de", "fre": "fr", "fra": "fr", "spa": "es", "ita": "it", "fin": "fi", "ice": "is",
	"isl": "is", "dut": "nl", "nld": "nl", "rus": "ru", "pol": "pl", "sme": "se", "por": "pt",
}

// languageOf answers the language of the text. That is the first language NB lists; later ones are
// often the original's or the catalogue's ("cze", "nob" is a Czech edition). An unknown code answers "".
func languageOf(m nbMetadata) string {
	if len(m.Languages) == 0 {
		return ""
	}
	return languageCodes[strings.ToLower(strings.TrimSpace(m.Languages[0].Code))]
}

// isNorwegian reports whether the text is in Norwegian, Bokmål or Nynorsk.
func isNorwegian(m nbMetadata) bool {
	code := languageOf(m)
	return code == "no" || code == "nn"
}

func genresOf(m nbMetadata) []string {
	var out []string
	seen := map[string]bool{}
	for _, g := range m.Subject.Genres {
		g = strings.TrimSpace(g)
		key := strings.ToLower(g)
		if g != "" && !seen[key] {
			seen[key] = true
			out = append(out, g)
		}
	}
	return out
}

// Words that mark a "series" as a publisher's imprint or book club line rather than a story series:
// "Aschehoug krim", "Damm pocket", "Bokklubbens barnebibliotek".
var imprintWords = []string{
	"pocket", "maxi", "bokklubb", "bibliotek", "utvalgte", "krim", "storpocket", "lydbok",
	"paperback", "billigbok", "serie", "klassikere", "skoleutgave", "lettlest",
}

// seriesOf answers the record's series, unless it looks like a publisher's imprint. NB gives no
// number in the series.
func seriesOf(m nbMetadata) string {
	publisher := strings.ToLower(strings.TrimSpace(m.OriginInfo.Publisher))
	publisherWord, _, _ := strings.Cut(publisher, " ")
	for _, raw := range m.Series {
		name := strings.TrimSpace(raw)
		// NB adds the language to some uniform series titles: "Harry Hole Norsk".
		name = strings.TrimSuffix(name, " Norsk")
		lower := strings.ToLower(name)
		if name == "" || (len(publisherWord) > 2 && strings.Contains(lower, publisherWord)) {
			continue
		}
		imprint := false
		for _, word := range imprintWords {
			if strings.Contains(lower, word) {
				imprint = true
				break
			}
		}
		if !imprint {
			return name
		}
	}
	return ""
}

// coverOf answers NB's scan of the front cover, about 1200 pixels tall.
func coverOf(item nbItem) string {
	if href := item.Links.ThumbnailCustom.Href; strings.Contains(href, "{width},{height}") {
		return strings.Replace(href, "{width},{height}", ",1200", 1)
	}
	return item.Links.ThumbnailLarge.Href
}

var (
	breakTags     = regexp.MustCompile(`(?i)<br\s*/?>|</?li[^>]*>`)
	paragraphTags = regexp.MustCompile(`(?i)</?p[^>]*>`)
	anyTag        = regexp.MustCompile(`<[^>]+>`)
	blankLines    = regexp.MustCompile(`\n{3,}`)
	spaces        = regexp.MustCompile(`[ \t]+`)
)

// cleanDescription turns the publisher's text into plain text with its paragraphs kept.
func cleanDescription(s string) string {
	s = strings.ReplaceAll(s, `\n`, "\n")
	s = breakTags.ReplaceAllString(s, "\n")
	s = paragraphTags.ReplaceAllString(s, "\n\n")
	s = anyTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\r", "")
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(spaces.ReplaceAllString(line, " "))
	}
	s = blankLines.ReplaceAllString(strings.Join(lines, "\n"), "\n\n")
	s = strings.TrimSpace(s)
	if len(s) > 50000 {
		s = s[:50000]
	}
	return s
}

// normalizeISBN answers a valid ISBN as 13 digits, or "" for anything that is not one.
func normalizeISBN(raw string) string {
	var digits strings.Builder
	for _, r := range raw {
		switch {
		case r >= '0' && r <= '9':
			digits.WriteRune(r)
		case r == 'X' || r == 'x':
			digits.WriteRune('X')
		case r == '-' || r == ' ':
		default:
			return ""
		}
	}
	s := digits.String()
	switch len(s) {
	case 13:
		if strings.ContainsRune(s, 'X') || !validISBN13(s) {
			return ""
		}
		return s
	case 10:
		if !validISBN10(s) {
			return ""
		}
		return isbn10to13(s)
	}
	return ""
}

func validISBN13(s string) bool {
	sum := 0
	for i, r := range s {
		d := int(r - '0')
		if i%2 == 1 {
			d *= 3
		}
		sum += d
	}
	return sum%10 == 0
}

func validISBN10(s string) bool {
	sum := 0
	for i, r := range s {
		var d int
		switch {
		case r == 'X' && i == 9:
			d = 10
		case r >= '0' && r <= '9':
			d = int(r - '0')
		default:
			return false
		}
		sum += d * (10 - i)
	}
	return sum%11 == 0
}

func isbn10to13(s string) string {
	body := "978" + s[:9]
	return body + strconv.Itoa(isbn13Check(body))
}

func isbn13Check(body string) int {
	sum := 0
	for i, r := range body {
		d := int(r - '0')
		if i%2 == 1 {
			d *= 3
		}
		sum += d
	}
	return (10 - sum%10) % 10
}

// isbn13to10 answers the 10-digit form of a 978 ISBN, or "".
func isbn13to10(s string) string {
	if len(s) != 13 || !strings.HasPrefix(s, "978") {
		return ""
	}
	body := s[3:12]
	sum := 0
	for i, r := range body {
		sum += int(r-'0') * (10 - i)
	}
	check := (11 - sum%11) % 11
	if check == 10 {
		return body + "X"
	}
	return body + strconv.Itoa(check)
}

// authorSurname answers the name NB indexes an author under: "Jo Nesbø" and "Nesbø, Jo" are both
// "Nesbø". Only the first author is used when several are given.
func authorSurname(author string) string {
	author = strings.TrimSpace(author)
	for _, sep := range []string{";", " & ", " og ", " and "} {
		if i := strings.Index(author, sep); i >= 0 {
			author = author[:i]
		}
	}
	if last, _, ok := strings.Cut(author, ","); ok {
		return strings.TrimSpace(last)
	}
	fields := strings.Fields(author)
	if len(fields) == 0 {
		return ""
	}
	return strings.Trim(fields[len(fields)-1], ".")
}

// mainTitle drops a subtitle: "Minnesota: roman" and "Minnesota - roman" are "Minnesota".
func mainTitle(title string) string {
	for _, sep := range []string{" : ", ": ", " - ", " – "} {
		if i := strings.Index(title, sep); i > 0 {
			return strings.TrimSpace(title[:i])
		}
	}
	return title
}

var foldAccents = strings.NewReplacer(
	"á", "a", "à", "a", "â", "a", "ä", "a", "é", "e", "è", "e", "ê", "e", "ë", "e", "í", "i",
	"ì", "i", "î", "i", "ï", "i", "ó", "o", "ò", "o", "ô", "o", "ö", "ø", "ú", "u", "ù", "u",
	"û", "u", "ü", "u", "ç", "c", "ñ", "n",
)

// fold makes titles comparable: lower case, accents dropped (æ, ø and å are letters in Norwegian
// and stay), punctuation ignored.
func fold(s string) string {
	s = foldAccents.Replace(strings.ToLower(s))
	var b strings.Builder
	space := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '-' || r == ':' || r == ',' || r == '.' || r == '!' || r == '?' || r == '\'' || r == '"' || r == '«' || r == '»' {
			space = b.Len() > 0
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	return b.String()
}
