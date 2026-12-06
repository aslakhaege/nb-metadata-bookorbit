# Nasjonalbiblioteket metadata provider

> Unofficial. Not made by or affiliated with Nasjonalbiblioteket, Sikt, Bokbasen or BookOrbit.

BookOrbit metadata for Norwegian books from [Nasjonalbiblioteket](https://www.nb.no), the National
Library of Norway. Through legal deposit it catalogues essentially every book published in Norway,
new releases included.

Descriptions and publisher covers come from Sikt's contents service, the one behind the description
pages in [Oria](https://oria.no). It serves the publishers' own texts from Bokbasen by ISBN. It is not
a documented API, and the texts and covers belong to their publishers: the provider passes them on
for your own library and stores nothing.

It runs beside BookOrbit as a small container. It is Go with the standard library only, built on the
[Go starter](https://github.com/bookorbit/bookorbit-metadata-providers/tree/main/starters/go), and the
image is a static binary on `scratch`, running as a non-root user.

## Run

Beside BookOrbit, on the same Docker network:

```yaml
services:
  nasjonalbiblioteket:
    image: ghcr.io/aslakhaege/nasjonalbiblioteket-provider:0.2.1
    restart: unless-stopped
```

Then in BookOrbit, go to **Settings > Metadata > Providers > External providers > Add provider** and
enter `http://nasjonalbiblioteket:8080`. The
[BookOrbit guide](https://github.com/bookorbit/bookorbit/blob/main/docs/METADATA_PROVIDERS.md) has
the steps.

To build it yourself, run `docker build -t nasjonalbiblioteket-provider .`, or with Go 1.23+,
`go run .`.

| Variable | Default | |
|---|---|---|
| `PORT` | `8080` | |
| `AUTH_TOKEN` | unset | When set, `/search` and `/book/{id}` require this exact `Authorization` header |
| `NB_API` | `https://api.nb.no/catalog/v1` | |
| `CONTENTS_API` | `https://api.bibs.aws.unit.no/contents` | Publisher descriptions and covers by ISBN |
| `CONTENTS_COVER_BASE` | `https://contents.bibs.aws.unit.no/` | Where the contents service's covers are served |
| `ENRICH_DESCRIPTIONS` | `true` | `false` answers from NB alone: no descriptions, NB's scanned covers |
| `REQUEST_INTERVAL_MS` | `250` | Smallest gap between requests sent to NB |
| `USER_AGENT` | `nasjonalbiblioteket-provider/<version> (+<this repo>)` | Sent with every upstream request |

Neither service needs a key. The provider spaces its calls to NB, whatever its clients ask for. A
caller that would wait more than 15 seconds for its turn gets `429` with `Retry-After`. Description
lookups run at most four at a time.

## Privacy

The title, author and ISBN BookOrbit asks about are sent to `api.nb.no`. The ISBNs of the editions
found are sent to `api.bibs.aws.unit.no`. Nothing else leaves the provider. Its log has the path,
status and duration of each request, never the query.

## Endpoints

| Route | |
|---|---|
| `GET /provider/info` | Key `nasjonalbiblioteket`, media `book`, lookup, the `isbn` and `limit` search parameters |
| `GET /search?query=&author=&isbn=&mediaType=&limit=` | `limit` defaults to 5, at most 20 |
| `GET /book/{id}` | An NB record id, such as `4cf25dab00f8c38d0548645ae65e0f6a` |

Status codes: `400` with no query and no ISBN, `401` for a bad token, `404` for an unknown id, `429`
with `Retry-After` when NB throttles or the queue is long, `502` when NB fails.

## Mapping

- **One record per edition.** Each match is one printing, with its own id, ISBN, publisher and year.
  The id is NB's record id, and `https://www.nb.no/items/{id}` is its public page.
- **ISBN search** looks the ISBN up directly and keeps only editions that list it. ISBN-10s and
  hyphens are accepted. An ISBN typed as the title is searched as an ISBN. When nothing is found and
  a title was given, it searches by title.
- **Title search** asks for the title with the author's surname. When nothing comes back, it tries
  the title alone, then the title without its subtitle, with and without the author. Matches with
  the asked-for title come first, then the asked-for author's, then editions with an ISBN and a
  cover, then the newest.
- **Authors** are the people NB credits as author or originator, written "Jo Nesbø".
  "Rowling, J.K. (Joanne Kathleen)" becomes "J.K. Rowling". Translators, illustrators and editors are
  left out.
- **Titles** come without a genre label such as "roman" as the subtitle, and without the statement
  of responsibility.
- **Series** is NB's series, without a number, which NB does not record. Publisher imprints and
  book-club lines such as "Aschehoug krim" or "Damm pocket" are left out.
- **Genres** are NB's genre terms, such as "Krim" and "Romaner".
- **Language** is mapped to two letters: `nob` → `no`, `nno` → `nn`, `eng` → `en`, and so on.
- **Description and cover** come from the publisher via the contents service when it has the
  edition's ISBN. The cover is the original file, often around 1500×2400. Otherwise the cover is
  NB's scan of the front cover at 1200 pixels tall, and there is no description. If the contents
  service fails during a search, the answer is marked `partial` so BookOrbit does not cache it as
  complete.
- **Every cover offered is served as an image.** BookOrbit refuses a cover whose `Content-Type` is
  not `image/*`, and the contents service serves some originals as `application/octet-stream`. The
  provider checks the original with a `HEAD` request first. When it is not served as an image, the
  cover is NB's scan, or, for an edition NB has not scanned, the publisher's small cover
  (about 290×450) if that is served as an image.

## Known gaps

- **No audiobooks.** NB's catalogue API has none, so audiobook searches answer an empty list.
- **No series numbers and no ratings.** NB has neither.
- **Older and foreign editions** often have no ISBN, so they get no description and only NB's scan,
  or no cover at all.
- **The contents service is not a documented API** and may change or go away. Descriptions and
  publisher covers would then stop, while everything from NB carries on. `ENRICH_DESCRIPTIONS=false`
  turns it off.
- **Why not ark.no?** ark.no doesn't allow automated access, so this uses NB's open API instead.

## Development

```bash
go test ./...                 # offline: tests answer from saved NB and contents responses in testdata/
go run .                      # then: curl 'localhost:8080/search?isbn=9788203195013'
```

To run the contract check, clone
[bookorbit-metadata-providers](https://github.com/bookorbit/bookorbit-metadata-providers) and, with
the provider running:

```bash
cd bookorbit-metadata-providers/conformance && go run . -url http://localhost:8080 -query "Hodejegerne"
```

## Maintaining

- **Release:** bump `version` in `main.go` with every change to the answers, since BookOrbit keys its
  cache on it. Then `git tag vX.Y.Z && git push origin vX.Y.Z`. The
  [publish workflow](.github/workflows/publish.yml) tests, checks that the tag matches `version`, and
  pushes `ghcr.io/aslakhaege/nasjonalbiblioteket-provider` as `X.Y.Z`, `X.Y` and `latest`, for amd64
  and arm64.
- **The key `nasjonalbiblioteket` never changes.** BookOrbit files every id under it.
- **BookOrbit's directory:** the entry in [`directory-entry.json`](directory-entry.json) is what is
  listed in
  [`directory.json`](https://github.com/bookorbit/bookorbit-metadata-providers/blob/main/directory.json).
  Bump its `version` there with each release, so admins are offered the current image.

## License

MIT, see [LICENSE](LICENSE).
