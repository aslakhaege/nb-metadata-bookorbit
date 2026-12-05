package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

type stubSource struct {
	result SearchResult
	book   *BookMetadata
	err    error
}

func (s stubSource) Search(context.Context, Query) (SearchResult, error) { return s.result, s.err }
func (s stubSource) Lookup(context.Context, string) (*BookMetadata, error) {
	return s.book, s.err
}

func TestSearchAnswersWithAMatchesList(t *testing.T) {
	source := stubSource{result: SearchResult{Matches: []BookMetadata{{ProviderID: "a", Title: "Hodejegerne"}}}}
	rec := httptest.NewRecorder()
	handleSearch(rec, httptest.NewRequest(http.MethodGet, "/search?query=hodejegerne", nil), source)

	var body struct{ Matches []BookMetadata }
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("status %d, err %v", rec.Code, err)
	}
	if len(body.Matches) != 1 || body.Matches[0].ProviderID != "a" {
		t.Fatalf("matches = %+v", body.Matches)
	}
}

func TestSearchWithNothingFoundIsAnEmptyListNotNull(t *testing.T) {
	rec := httptest.NewRecorder()
	handleSearch(rec, httptest.NewRequest(http.MethodGet, "/search?query=nothing", nil), stubSource{})
	if got := rec.Body.String(); got != "{\"matches\":[]}\n" {
		t.Fatalf("body = %q", got)
	}
}

func TestSearchMarksAPartialAnswer(t *testing.T) {
	rec := httptest.NewRecorder()
	handleSearch(rec, httptest.NewRequest(http.MethodGet, "/search?query=x", nil), stubSource{result: SearchResult{Partial: true}})
	if got := rec.Body.String(); got != "{\"matches\":[],\"partial\":true}\n" {
		t.Fatalf("body = %q", got)
	}
}

func TestSearchWithoutAQueryIsABadRequest(t *testing.T) {
	rec := httptest.NewRecorder()
	handleSearch(rec, httptest.NewRequest(http.MethodGet, "/search?author=Nesb%C3%B8", nil), stubSource{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestLookupAnswers404ForAnUnknownID(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /book/{id}", func(w http.ResponseWriter, r *http.Request) { handleLookup(w, r, stubSource{}) })
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/book/missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestSourceErrorsMapToTheStatusCodesTheContractDefines(t *testing.T) {
	cases := map[error]int{
		&RateLimitedError{RetryAfterSeconds: 30}: http.StatusTooManyRequests,
		context.DeadlineExceeded:                 http.StatusBadGateway,
	}
	for err, want := range cases {
		rec := httptest.NewRecorder()
		handleSearch(rec, httptest.NewRequest(http.MethodGet, "/search?query=x", nil), stubSource{err: err})
		if rec.Code != want {
			t.Fatalf("%v: status = %d, want %d", err, rec.Code, want)
		}
	}
}

func TestAuthTokenGuardsSearchButNotInfo(t *testing.T) {
	t.Setenv("AUTH_TOKEN", "Bearer s3cret")
	guarded := requireAuth(func(w http.ResponseWriter, r *http.Request) { handleSearch(w, r, stubSource{}) })

	rec := httptest.NewRecorder()
	guarded(rec, httptest.NewRequest(http.MethodGet, "/search?query=x", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("without token: status = %d", rec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/search?query=x", nil)
	req.Header.Set("Authorization", "Bearer s3cret")
	rec = httptest.NewRecorder()
	guarded(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("with token: status = %d", rec.Code)
	}
	if info()["authenticationRequired"] != true {
		t.Fatal("info does not declare authenticationRequired")
	}
}

func TestInfoDeclaresThePermanentKey(t *testing.T) {
	got := info()
	if got["key"] != "nasjonalbiblioteket" || got["name"] == "" || got["version"] != version {
		t.Fatalf("info = %+v", got)
	}
}
