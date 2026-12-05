// A BookOrbit metadata provider for Norwegian books, answered from Nasjonalbiblioteket (the National
// Library of Norway) and enriched with publisher descriptions and covers. Built on the Go starter
// from github.com/bookorbit/bookorbit-metadata-providers: this file serves the contract, source.go
// talks to the upstream APIs and mapping.go turns their records into books.
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// Bump with every change to the answers: BookOrbit keys its cache on it.
const version = "0.1.0"

// The permanent key BookOrbit files every id under. Never change it.
const providerKey = "nasjonalbiblioteket"

const brandColor = "#550029"

// Info is GET /provider/info. Only Name is required by the spec; the rest are optional extensions
// BookOrbit reads, and every one has a default if you leave it out.
func info() map[string]any {
	return map[string]any{
		"name":                   "Nasjonalbiblioteket",
		"version":                version,
		"authenticationRequired": os.Getenv("AUTH_TOKEN") != "",
		"key":                    providerKey,
		"avatarUrl":              "https://www.nb.no/content/uploads/2025/09/cropped-fav-192x192.png",
		"color":                  brandColor,
		"mediaTypes":             []string{"book"},
		"lookup":                 true,
		"searchParams":           []string{"isbn", "limit"},
		"supportedFields": []string{
			"title", "subtitle", "description", "cover", "authors", "publisher", "isbn",
			"publishedYear", "language", "pageCount", "seriesName", "genres",
		},
		"bookUrlTemplate": "https://www.nb.no/items/{id}",
		"idMaxLength":     32,
		"rateLimit":       map[string]int{"maxConcurrency": 2, "minIntervalMs": 0},
		"coverShape":      "portrait",
	}
}

func main() {
	source := newNBSource(sourceConfig{
		NBAPI:       env("NB_API", "https://api.nb.no/catalog/v1"),
		ContentsAPI: env("CONTENTS_API", "https://api.bibs.aws.unit.no/contents"),
		CoverBase:   env("CONTENTS_COVER_BASE", "https://contents.bibs.aws.unit.no/"),
		UserAgent:   env("USER_AGENT", "nasjonalbiblioteket-provider/"+version+" (+https://github.com/aslakhaege/nb-metadata-bookorbit)"),
		Interval:    time.Duration(envInt("REQUEST_INTERVAL_MS", 250)) * time.Millisecond,
		Enrich:      env("ENRICH_DESCRIPTIONS", "true") != "false",
	})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /provider/info", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, info()) })
	mux.HandleFunc("GET /search", requireAuth(func(w http.ResponseWriter, r *http.Request) { handleSearch(w, r, source) }))
	mux.HandleFunc("GET /book/{id}", requireAuth(func(w http.ResponseWriter, r *http.Request) { handleLookup(w, r, source) }))

	port := env("PORT", "8080")
	srv := &http.Server{Addr: ":" + port, Handler: logRequests(mux), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 30 * time.Second}
	log.Printf("listening on :%s (version %s)", port, version)
	log.Fatal(srv.ListenAndServe())
}

func handleSearch(w http.ResponseWriter, r *http.Request, source Source) {
	q := r.URL.Query()
	query := Query{
		Title:     strings.TrimSpace(q.Get("query")),
		Author:    strings.TrimSpace(q.Get("author")),
		ISBN:      strings.TrimSpace(q.Get("isbn")),
		MediaType: q.Get("mediaType"),
		Limit:     clamp(q.Get("limit"), 5, 1, 20),
	}
	if query.Title == "" && query.ISBN == "" {
		writeError(w, http.StatusBadRequest, "query is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	result, err := source.Search(ctx, query)
	if err != nil {
		writeSourceError(w, err)
		return
	}
	matches := result.Matches
	if matches == nil {
		matches = []BookMetadata{}
	}
	body := map[string]any{"matches": matches}
	if result.Partial {
		body["partial"] = true
	}
	writeJSON(w, http.StatusOK, body)
}

func handleLookup(w http.ResponseWriter, r *http.Request, source Source) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	book, err := source.Lookup(ctx, r.PathValue("id"))
	if err != nil {
		writeSourceError(w, err)
		return
	}
	if book == nil {
		writeError(w, http.StatusNotFound, "Not found")
		return
	}
	writeJSON(w, http.StatusOK, book)
}

// Status codes are part of the contract: BookOrbit backs off on 429 and treats 5xx as a failure it
// may answer from its cache, never as "no results".
func writeSourceError(w http.ResponseWriter, err error) {
	var limited *RateLimitedError
	if errors.As(err, &limited) {
		w.Header().Set("Retry-After", strconv.Itoa(limited.RetryAfterSeconds))
		writeError(w, http.StatusTooManyRequests, "rate limited")
		return
	}
	log.Printf("source failed: %v", err)
	writeError(w, http.StatusBadGateway, "source unavailable")
}

func requireAuth(next http.HandlerFunc) http.HandlerFunc {
	token := os.Getenv("AUTH_TOKEN")
	return func(w http.ResponseWriter, r *http.Request) {
		if token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(token)) != 1 {
			writeError(w, http.StatusUnauthorized, "Unauthorized")
			return
		}
		next(w, r)
	}
}

// logRequests logs the path and status of each request. Never the query string: it is someone's
// reading.
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		path := r.URL.Path
		if strings.HasPrefix(path, "/book/") {
			path = "/book/{id}"
		}
		log.Printf("%s %s %d %s", r.Method, path, rec.status, time.Since(start).Round(time.Millisecond))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(status int) {
	s.status = status
	s.ResponseWriter.WriteHeader(status)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func clamp(raw string, fallback, min, max int) int {
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	if n < min {
		return min
	}
	if n > max {
		return max
	}
	return n
}

func env(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func envInt(key string, fallback int) int {
	n, err := strconv.Atoi(os.Getenv(key))
	if err != nil || n < 0 {
		return fallback
	}
	return n
}
