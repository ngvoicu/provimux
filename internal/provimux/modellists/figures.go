package modellists

// The entries Provimux holds from providers.dev (prices-and-cache.md 4 and 6.2): every summary of the providers
// the request-to-provider map can name, each kept exactly as providers.dev gave it. Provimux's own readers
// (summaries.go: the lists' limits, Savings) read those summaries as they are; contract 1 of the figures is a
// frozen view worked out from them (figures_contract1.go).
//
// One request, the same for every user: GET /api/v1/entries?provider=<the fixed set>&limit=200&offset=<0,
// 200, ...>, page after page until next_offset is null (at most 10), each page with If-None-Match when its
// ETag is held, a User-Agent and nothing else; a redirect is followed only to the same host over https. A
// fetched document replaces the held one only when every page is a 200 or a 304, well-formed, at most 8 MB,
// every page names one dataset_version and one total, together they hold total entries, at least one entry
// is held, generated_at is not before the held document's and not more than 24 hours ahead of the gateway's
// clock. A summary that does not name its own provider and model, or of a provider not asked for, is left out
// alone. Nothing here decides which entry an answer is (6.1).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/MoeForge/moego/json"
)

const (
	// FiguresFileName is the disk copy of the last accepted figures, beside published.json.
	FiguresFileName = "figures.json"
	// FiguresSchema is the version of the disk copy. 2: the summaries as received (1 held contract 1's
	// records). A change raises it, so an older file is ignored and replaced by the next fetch.
	FiguresSchema = 2
	// FiguresPageLimit is the page size Provimux asks for: providers.dev's largest (API 1.6).
	FiguresPageLimit = 200
	// FiguresMaxPages bounds the pages of one fetch.
	FiguresMaxPages = 10
	// FiguresContract is the contract number of the kept record (prices-and-cache.md 5).
	FiguresContract = 1
	// FiguresSource is where the figures come from.
	FiguresSource = "https://providers.dev"
	// maxFiguresPageBytes bounds one page, as the listings are bounded.
	maxFiguresPageBytes = 8 << 20
	// maxFiguresFileBytes bounds the disk copy: every page's summaries together.
	maxFiguresFileBytes = FiguresMaxPages * maxFiguresPageBytes
	// FiguresMaxAhead is how far a document's generated_at may be ahead of the gateway's clock; a later one is
	// refused, from the network and from the disk copy.
	FiguresMaxAhead = 24 * time.Hour
	// maxFiguresTokens is the largest token count kept: the largest integer a JSON number carries exactly. A
	// larger window, limit or tier is left out, never clamped.
	maxFiguresTokens = 1<<53 - 1
	// maxFiguresRedirects bounds the redirects one page follows.
	maxFiguresRedirects = 10
)

// Why a fetched or stored document is refused, beside the codes of FetchError. Each is wrapped in a FetchError of
// category invalid_response.
var (
	// ErrNoEntries: no entry of the document is held (every one left out, or total 0).
	ErrNoEntries = errors.New("no entry Provimux can hold")
	// ErrAhead: generated_at is more than FiguresMaxAhead ahead of the gateway's clock.
	ErrAhead = errors.New("generated_at more than 24 hours ahead of the gateway's clock")
)

// EntriesURL is providers.dev's entries resource. Tests point the client elsewhere; nothing in the config
// changes it.
const EntriesURL = "https://providers.dev/api/v1/entries"

// entryPageBase is the site's page of an entry; a record's url is built on it whatever base was asked.
const entryPageBase = "https://providers.dev/entries/"

// FigureProviders returns the fixed set the entries request asks for, sorted: every provider the map of
// prices-and-cache.md 6.1 can name (EntryProviders). It is the same for every user, whatever accounts he holds,
// so the request tells the server nothing about him.
func FigureProviders() []string { return EntryProviders() }

func isFigureProvider(provider string) bool { return slices.Contains(entryProviders, provider) }

// FiguresRequestURL is one page of the request Provimux sends, built on base.
func FiguresRequestURL(base string, offset int) string {
	query := url.Values{}
	query.Set("provider", strings.Join(FigureProviders(), ","))
	query.Set("limit", fmt.Sprint(FiguresPageLimit))
	query.Set("offset", fmt.Sprint(offset))
	return base + "?" + query.Encode()
}

// EntryPageURL is the entry's page on providers.dev: each segment of the reference escaped on its own.
func EntryPageURL(provider, model string) string {
	segments := strings.Split(EntryRef(provider, model), "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return entryPageBase + strings.Join(segments, "/") + "/"
}

// ---- the document, its pages and the fetch

// FiguresPage is what Provimux keeps of one page: enough to send If-None-Match and to reuse the page on 304.
type FiguresPage struct {
	Offset     int      `json:"offset"`
	ETag       string   `json:"etag"`
	NextOffset *int     `json:"next_offset"`
	Count      int      `json:"count"` // entries on the page, read or not
	Refs       []string `json:"refs"`  // the entries kept from it
}

// FiguresDocument is an accepted answer, as held in memory and written to figures.json. It is never changed
// once made: a new answer makes a new document.
type FiguresDocument struct {
	Schema         int           `json:"schema"`
	Providers      string        `json:"providers"` // the request's provider filter: its ETags are for it only
	DatasetVersion string        `json:"dataset_version"`
	GeneratedAt    time.Time     `json:"generated_at"`
	FetchedAt      time.Time     `json:"fetched_at"`
	Total          int           `json:"total"`
	Pages          []FiguresPage `json:"pages"`
	// Summaries holds each entry summary exactly as providers.dev gave it, by ref.
	Summaries map[string]json.RawMessage `json:"summaries"`
	Unread    int                        `json:"unread"` // entries of the pages Provimux left out
	// Entries is contract 1's record of each summary it can read (figures_contract1.go), worked out once when
	// the document is made or read from disk; never written.
	Entries map[string]Figures `json:"-"`
}

// withContract1 fills Entries from Summaries: contract 1's record of each summary it can read.
func (d *FiguresDocument) withContract1() *FiguresDocument {
	d.Entries = make(map[string]Figures, len(d.Summaries))
	for ref, raw := range d.Summaries {
		if entry, err := ReadEntrySummary(raw); err == nil && EntryRef(entry.Provider, entry.Model) == ref {
			d.Entries[ref] = entry
		}
	}
	return d
}

// Summary is the held summary of ref, as providers.dev gave it; nil when none is held.
func (d *FiguresDocument) Summary(ref string) json.RawMessage {
	if d == nil {
		return nil
	}
	return d.Summaries[ref]
}

// WithFetchedAt is the document answered again unchanged (every page 304) at t.
func (d *FiguresDocument) WithFetchedAt(t time.Time) *FiguresDocument {
	copied := *d
	copied.FetchedAt = t.UTC()
	return &copied
}

// FiguresResult is a fetch that got an answer: every page 304 (NotModified), or a document to accept.
type FiguresResult struct {
	NotModified bool
	Document    *FiguresDocument
}

type figuresPageJSON struct {
	Meta *struct {
		DatasetVersion string `json:"dataset_version"`
		GeneratedAt    string `json:"generated_at"`
	} `json:"meta"`
	Total      *int              `json:"total"`
	Offset     *int              `json:"offset"`
	NextOffset *int              `json:"next_offset"`
	Data       []json.RawMessage `json:"data"`
}

// FetchFigures asks every page, each within pageTimeout. held is the held document (nil without one). now is
// the gateway's clock. A result with NotModified means every page answered 304: the held document is current.
func FetchFigures(ctx context.Context, client *http.Client, base string, held *FiguresDocument, userAgent string,
	now time.Time, pageTimeout time.Duration) (FiguresResult, error) {
	if client == nil {
		client = http.DefaultClient
	}
	// The caller's client (its proxy, its transport) with this request's own rule for redirects.
	following := *client
	following.CheckRedirect = figuresRedirect
	client = &following
	providers := strings.Join(FigureProviders(), ",")
	heldPages := map[int]*FiguresPage{}
	if held != nil && held.Providers == providers {
		// An ETag is sent back only to the URL it came from: never after the fixed set changed.
		for i := range held.Pages {
			heldPages[held.Pages[i].Offset] = &held.Pages[i]
		}
	}
	doc := &FiguresDocument{Schema: FiguresSchema, Providers: providers, FetchedAt: now.UTC(), Summaries: map[string]json.RawMessage{}}
	allNotModified, count := true, 0
	offset := 0
	for i := 0; ; i++ {
		if i == FiguresMaxPages {
			return FiguresResult{}, failure(FailureResponse, fmt.Errorf("more than %d pages", FiguresMaxPages))
		}
		heldPage := heldPages[offset]
		etag := ""
		if heldPage != nil {
			etag = heldPage.ETag
		}
		status, body, respETag, err := getFiguresPage(ctx, client, FiguresRequestURL(base, offset), etag, userAgent, pageTimeout)
		if err != nil {
			return FiguresResult{}, err
		}
		var page FiguresPage
		var version string
		var generated time.Time
		var total int
		switch {
		case status == http.StatusNotModified && etag != "":
			// The page is the held one, byte for byte: its entries are the held ones.
			page = *heldPage
			version, generated, total = held.DatasetVersion, held.GeneratedAt, held.Total
			for _, ref := range page.Refs {
				summary, ok := held.Summaries[ref]
				if !ok {
					return FiguresResult{}, failure(FailureResponse, errors.New("a held page names an entry not held"))
				}
				if _, dup := doc.Summaries[ref]; dup {
					return FiguresResult{}, failure(FailureResponse, fmt.Errorf("entry %s on two pages", ref))
				}
				doc.Summaries[ref] = summary
			}
			doc.Unread += page.Count - len(page.Refs)
		case status == http.StatusOK:
			allNotModified = false
			var parsed *figuresPageParsed
			parsed, err = parseFiguresPage(body, offset)
			if err != nil {
				return FiguresResult{}, failure(FailureResponse, err)
			}
			version, generated, total = parsed.version, parsed.generated, parsed.total
			page = FiguresPage{Offset: offset, ETag: respETag, NextOffset: parsed.next, Count: parsed.count, Refs: []string{}}
			for _, held := range parsed.summaries {
				if _, dup := doc.Summaries[held.ref]; dup {
					return FiguresResult{}, failure(FailureResponse, fmt.Errorf("entry %s on two pages", held.ref))
				}
				doc.Summaries[held.ref] = held.raw
				page.Refs = append(page.Refs, held.ref)
			}
			doc.Unread += parsed.count - len(parsed.summaries)
		default:
			return FiguresResult{}, &FetchError{Category: FailureHTTP, Status: status}
		}
		if i == 0 {
			doc.DatasetVersion, doc.GeneratedAt, doc.Total = version, generated, total
			if generated.After(now.Add(FiguresMaxAhead)) {
				return FiguresResult{}, failure(FailureResponse, ErrAhead)
			}
		} else if version != doc.DatasetVersion || !generated.Equal(doc.GeneratedAt) || total != doc.Total {
			return FiguresResult{}, failure(FailureResponse, errors.New("the pages are of two datasets"))
		}
		doc.Pages = append(doc.Pages, page)
		count += page.Count
		if page.NextOffset == nil {
			break
		}
		if *page.NextOffset <= offset {
			return FiguresResult{}, failure(FailureResponse, errors.New("next_offset does not move on"))
		}
		offset = *page.NextOffset
	}
	if count != doc.Total {
		return FiguresResult{}, failure(FailureResponse, fmt.Errorf("incomplete answer: %d of %d entries", count, doc.Total))
	}
	if len(doc.Summaries) == 0 {
		// Never replaces a held document, and is no document to hold.
		return FiguresResult{}, failure(FailureResponse, ErrNoEntries)
	}
	if allNotModified && held != nil {
		return FiguresResult{NotModified: true}, nil
	}
	return FiguresResult{Document: doc.withContract1()}, nil
}

// figuresRedirect follows a redirect only to the same host and port over https; any other answers as the
// redirect itself, a status the fetch does not accept.
func figuresRedirect(req *http.Request, via []*http.Request) error {
	if len(via) == 0 {
		return nil
	}
	if len(via) >= maxFiguresRedirects || req.URL.Scheme != "https" || !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
		return http.ErrUseLastResponse
	}
	return nil
}

func getFiguresPage(ctx context.Context, client *http.Client, pageURL, etag, userAgent string, timeout time.Duration) (int, []byte, string, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return 0, nil, "", failure(FailureNetwork, err)
	}
	req.Header.Set("User-Agent", userAgent)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, "", failure(FailureNetwork, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil, "", nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFiguresPageBytes+1))
	if err != nil {
		// A body cut off in transfer: the answer never arrived whole.
		return 0, nil, "", failure(FailureNetwork, err)
	}
	if len(body) > maxFiguresPageBytes {
		return 0, nil, "", failure(FailureResponse, errors.New("page larger than 8 MB"))
	}
	return resp.StatusCode, body, strings.TrimSpace(resp.Header.Get("ETag")), nil
}

type figuresPageParsed struct {
	version   string
	generated time.Time
	total     int
	next      *int
	count     int
	summaries []heldSummary
}

// heldSummary is one summary of a page, kept as providers.dev gave it.
type heldSummary struct {
	ref string
	raw json.RawMessage
}

// parseFiguresPage reads one page of GET /api/v1/entries. The envelope must be whole. Each summary is kept as it
// is, byte for byte; one that is not an object naming its own provider and model (ref is provider/model), or of
// a provider not asked for, is left out alone.
func parseFiguresPage(body []byte, offset int) (*figuresPageParsed, error) {
	var page figuresPageJSON
	if err := json.Unmarshal(body, &page); err != nil {
		return nil, fmt.Errorf("malformed answer: %w", err)
	}
	if page.Meta == nil || page.Data == nil || page.Total == nil || page.Offset == nil {
		return nil, errors.New("malformed answer: meta, total, offset or data missing")
	}
	version := strings.TrimSpace(page.Meta.DatasetVersion)
	generated, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(page.Meta.GeneratedAt))
	if err != nil || version == "" {
		return nil, errors.New("malformed answer: dataset_version or generated_at")
	}
	if *page.Offset != offset || *page.Total < 0 {
		return nil, fmt.Errorf("malformed answer: offset %d for %d", *page.Offset, offset)
	}
	parsed := &figuresPageParsed{version: version, generated: generated.UTC(), total: *page.Total, next: page.NextOffset, count: len(page.Data)}
	for _, raw := range page.Data {
		if ref, ok := summaryRef(raw); ok {
			parsed.summaries = append(parsed.summaries, heldSummary{ref: ref, raw: append(json.RawMessage(nil), raw...)})
		}
	}
	return parsed, nil
}

// summaryRef is the ref of a summary Provimux holds: an object whose ref is its provider and model joined, of a
// provider the request asks for.
func summaryRef(raw json.RawMessage) (string, bool) {
	var head struct {
		Ref      *string `json:"ref"`
		Provider *string `json:"provider"`
		Model    *string `json:"model"`
	}
	if json.Unmarshal(raw, &head) != nil {
		return "", false
	}
	provider, model := trimmed(head.Provider), trimmed(head.Model)
	ref := EntryRef(provider, model)
	if ref == "" || trimmed(head.Ref) != ref || !isFigureProvider(provider) {
		return "", false
	}
	return ref, true
}

// AcceptFigures decides whether a fetched document replaces the held one (nil without one): not when it was
// generated before the held one (ErrOlder).
func AcceptFigures(held, fetched *FiguresDocument) (*FiguresDocument, error) {
	if fetched == nil {
		return held, nil
	}
	if held != nil && fetched.GeneratedAt.Before(held.GeneratedAt) {
		return held, ErrOlder
	}
	return fetched, nil
}

// ---- the disk copy

// ReadFigures returns the disk copy of the last accepted figures, read at the gateway's clock now. It first
// removes what an interrupted write left (.figures.json.*.tmp). ErrNotCached without a copy; any other error
// means the file was damaged or foreign and was ignored (warned once). The file is the gateway's own: its
// entries are not read again as a fetched page's are. A copy generated more than FiguresMaxAhead ahead of now
// is ignored.
func (s *Store) ReadFigures(now time.Time) (*FiguresDocument, error) {
	if s == nil || s.dir == "" {
		return nil, ErrNotCached
	}
	s.removeFiguresLeftovers()
	file, err := os.Open(filepath.Join(s.dir, FiguresFileName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotCached
		}
		s.warnOnce("read:"+FiguresFileName, "model lists cache: cannot read %s: %v", FiguresFileName, err)
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxFiguresFileBytes+1))
	if err == nil && len(data) > maxFiguresFileBytes {
		err = fmt.Errorf("larger than %d bytes", maxFiguresFileBytes)
	}
	var doc FiguresDocument
	if err == nil {
		err = json.Unmarshal(data, &doc)
	}
	if err == nil && doc.Schema == figuresSchemaContract1 {
		// pmx.3's copy: contract 1's records, no summaries. Held as they are, so an upgrade without network keeps
		// the figures it had; the next accepted fetch replaces them with the summaries.
		var records struct {
			Entries map[string]Figures `json:"entries"`
		}
		if err = json.Unmarshal(data, &records); err == nil {
			doc.Entries, doc.Summaries = records.Entries, map[string]json.RawMessage{}
			err = doc.checkContract1(now)
		}
		if err == nil {
			return &doc, nil
		}
	} else if err == nil {
		err = doc.check(now)
	}
	if err != nil {
		s.warnOnce("bad:"+FiguresFileName, "model lists cache: ignoring %s (%v); the next accepted document replaces it", FiguresFileName, err)
		return nil, err
	}
	return doc.withContract1(), nil
}

// figuresSchemaContract1 is the disk schema of pmx.3 and before: contract 1's records under "entries".
const figuresSchemaContract1 = 1

// checkContract1 is pmx.3's check of its disk copy: dates, pages, and every record under its own ref, of a provider
// the request asks for.
func (d *FiguresDocument) checkContract1(now time.Time) error {
	switch {
	case strings.TrimSpace(d.DatasetVersion) == "":
		return errors.New("no dataset version")
	case d.GeneratedAt.IsZero() || d.FetchedAt.IsZero():
		return errors.New("no dates")
	case d.GeneratedAt.After(now.Add(FiguresMaxAhead)):
		return ErrAhead
	case len(d.Pages) == 0 || len(d.Pages) > FiguresMaxPages:
		return errors.New("no pages")
	case len(d.Entries) == 0:
		return errors.New("no entries")
	}
	refs := 0
	for _, page := range d.Pages {
		for _, ref := range page.Refs {
			if _, ok := d.Entries[ref]; !ok {
				return fmt.Errorf("page %d names %q, which is not held", page.Offset, ref)
			}
		}
		refs += len(page.Refs)
	}
	if refs != len(d.Entries) {
		return errors.New("entries outside the pages")
	}
	for ref, entry := range d.Entries {
		if ref != EntryRef(entry.Provider, entry.Model) || !isFigureProvider(entry.Provider) || entry.Model == "" {
			return fmt.Errorf("entry %q is not valid", ref)
		}
	}
	return nil
}

// removeFiguresLeftovers removes the temporary files of an interrupted write of figures.json.
func (s *Store) removeFiguresLeftovers() {
	leftovers, _ := filepath.Glob(filepath.Join(s.dir, "."+FiguresFileName+".*.tmp"))
	for _, leftover := range leftovers {
		_ = os.Remove(leftover)
	}
}

func (d *FiguresDocument) check(now time.Time) error {
	switch {
	case d.Schema != FiguresSchema:
		return fmt.Errorf("schema %d", d.Schema)
	case strings.TrimSpace(d.DatasetVersion) == "":
		return errors.New("no dataset version")
	case d.GeneratedAt.IsZero() || d.FetchedAt.IsZero():
		return errors.New("no dates")
	case d.GeneratedAt.After(now.Add(FiguresMaxAhead)):
		return ErrAhead
	case len(d.Pages) == 0 || len(d.Pages) > FiguresMaxPages:
		return errors.New("no pages")
	case len(d.Summaries) == 0:
		return errors.New("no entries")
	}
	refs := 0
	for _, page := range d.Pages {
		for _, ref := range page.Refs {
			if _, ok := d.Summaries[ref]; !ok {
				return fmt.Errorf("page %d names %q, which is not held", page.Offset, ref)
			}
		}
		refs += len(page.Refs)
	}
	if refs != len(d.Summaries) {
		return errors.New("entries outside the pages")
	}
	for ref, raw := range d.Summaries {
		if held, ok := summaryRef(raw); !ok || held != ref {
			return fmt.Errorf("entry %q is not valid", ref)
		}
	}
	return nil
}

// WriteFigures stores the accepted figures: mode 0600, a temporary file renamed over the old one.
func (s *Store) WriteFigures(doc *FiguresDocument) error {
	if s == nil || s.dir == "" || doc == nil {
		return nil
	}
	data, err := json.Marshal(doc)
	if err == nil {
		err = WriteFileAtomic(s.dir, FiguresFileName, data)
	}
	if err != nil {
		s.warnOnce("write", "model lists cache: cannot write to %s (%v); lists stay in memory only", s.dir, err)
		return err
	}
	s.clearWarning("bad:" + FiguresFileName)
	s.clearWarning("write")
	return nil
}

// ---- small helpers

// isEntryRef reports whether value is of the contract's EntryRef form: "<provider>/<model>", a provider
// without a slash and a model of at least one character.
func isEntryRef(value string) bool {
	slash := strings.IndexByte(value, '/')
	return slash > 0 && slash < len(value)-1 && !strings.ContainsAny(value, "\n\r")
}

func validPrice(value float64) bool {
	return value >= 0 && !math.IsInf(value, 0) && !math.IsNaN(value)
}

func trimmed(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

// oneOf returns the value when it is one of allowed, else fallback.
func oneOf(value *string, fallback string, allowed ...string) string {
	if v := trimmed(value); slices.Contains(allowed, v) {
		return v
	}
	return fallback
}

func day(value *string) *string {
	if value == nil || !isDay(*value) {
		return nil
	}
	return copyString(value)
}

func copyString(value *string) *string {
	if value == nil {
		return nil
	}
	v := *value
	return &v
}

func copyFloat(value *float64) *float64 {
	if value == nil || *value < 0 || math.IsNaN(*value) || math.IsInf(*value, 0) {
		return nil
	}
	v := *value
	return &v
}

func copyNonNegative(value *int) *int {
	if value == nil || *value < 0 {
		return nil
	}
	v := *value
	return &v
}

func intPtr(v int) *int { return &v }
