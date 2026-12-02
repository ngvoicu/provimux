package modellists

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists/pdentries"
)

// The rules of prices-and-cache.md on what a fetch and the disk copy refuse, and the values a broken summary carries
// that are left out. Every fetch goes to a stand-in on loopback; none reaches the real site.

// figuresRefusal is the fetch's failure, or the test fails.
func figuresRefusal(t *testing.T, err error, category string, status int) *FetchError {
	t.Helper()
	var fetchErr *FetchError
	if !errors.As(err, &fetchErr) || fetchErr.Category != category || fetchErr.Status != status {
		t.Fatalf("want a %s/%d failure, got %v", category, status, err)
	}
	return fetchErr
}

// figuresEnvelope is one page of GET /api/v1/entries holding every entry given.
func figuresEnvelope(t *testing.T, version, generated string, entries []json.RawMessage) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"meta":  map[string]any{"dataset_version": version, "generated_at": generated},
		"total": len(entries), "limit": FiguresPageLimit, "offset": 0, "next_offset": nil, "data": entries,
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// A document of which no entry can be held never replaces a held one, and is no document to hold: every summary
// without its ref, or a dataset of 0 entries, is refused as invalid_response (ErrNoEntries), held or not.
func TestFiguresDocumentWithoutAReadableEntryIsRefused(t *testing.T) {
	fixture, _ := loadFiguresFixture(t)
	entries := figuresVolume(t, 450)
	seed, err := fetchFiguresFrom(newFiguresStandIn(t, entries, fixture.Version, fixture.Generated), nil)
	if err != nil || len(seed.Document.Summaries) != 450 {
		t.Fatalf("seed: %v", err)
	}
	held := seed.Document
	unreadable := make([]json.RawMessage, len(entries))
	for i, raw := range entries {
		// providers.dev renames the field every summary names itself by.
		unreadable[i] = pdentries.Edit(raw, func(entry map[string]any) {
			entry["reference"] = entry["ref"]
			delete(entry, "ref")
		})
	}
	for name, set := range map[string][]json.RawMessage{"every entry unreadable": unreadable, "total 0": {}} {
		for _, h := range []*FiguresDocument{held, nil} {
			server := newFiguresStandIn(t, set, "ds-next", fixture.Generated)
			result, errFetch := fetchFiguresFrom(server, h)
			figuresRefusal(t, errFetch, FailureResponse, 0)
			if !errors.Is(errFetch, ErrNoEntries) || result.Document != nil || result.NotModified {
				t.Fatalf("%s (held %v): %+v %v", name, h != nil, result, errFetch)
			}
		}
	}
	if len(held.Summaries) != 450 || held.DatasetVersion != fixture.Version {
		t.Fatal("the held document was changed")
	}
}

// A generated_at more than 24 hours ahead of the gateway's clock is refused, from the network (at its first page)
// and from the disk copy; 24 hours ahead exactly is not.
func TestFiguresGeneratedFarAheadOfTheClockIsRefused(t *testing.T) {
	fixture, _ := loadFiguresFixture(t)
	generated, err := time.Parse(time.RFC3339Nano, fixture.Generated)
	if err != nil {
		t.Fatal(err)
	}
	server := newFiguresStandIn(t, figuresVolume(t, 450), fixture.Version, fixture.Generated)
	tooEarly, inTime := generated.Add(-FiguresMaxAhead-time.Second), generated.Add(-FiguresMaxAhead)
	fetch := func(now time.Time) (FiguresResult, error) {
		return FetchFigures(context.Background(), server.Client(), server.EntriesURL(), nil, "provimux/test", now, 5*time.Second)
	}
	result, err := fetch(tooEarly)
	figuresRefusal(t, err, FailureResponse, 0)
	if !errors.Is(err, ErrAhead) || result.Document != nil || len(server.Requests()) != 1 {
		t.Fatalf("ahead: %v after %d requests", err, len(server.Requests()))
	}
	result, err = fetch(inTime)
	if err != nil || len(result.Document.Summaries) != 450 {
		t.Fatalf("24 hours ahead exactly: %v", err)
	}

	dir := t.TempDir()
	if err = NewStore(dir).WriteFigures(result.Document); err != nil {
		t.Fatal(err)
	}
	store := NewStore(dir)
	if doc, errRead := store.ReadFigures(tooEarly); !errors.Is(errRead, ErrAhead) || doc != nil || !store.warned["bad:"+FiguresFileName] {
		t.Fatalf("a disk copy ahead of the clock: %v", errRead)
	}
	if doc, errRead := NewStore(dir).ReadFigures(inTime); errRead != nil || len(doc.Summaries) != 450 {
		t.Fatalf("a disk copy 24 hours ahead exactly: %v", errRead)
	}

	// The bound is 24 hours, as decided, and not whatever the constant says: a clock 24 hours and a millisecond, or 25
	// hours, behind the dataset is refused on both paths.
	for _, behind := range []time.Duration{24*time.Hour + time.Millisecond, 25 * time.Hour} {
		clock := generated.Add(-behind)
		if _, errFetch := fetch(clock); !errors.Is(errFetch, ErrAhead) {
			t.Fatalf("%s behind: the fetch gave %v", behind, errFetch)
		}
		if _, errRead := NewStore(dir).ReadFigures(clock); !errors.Is(errRead, ErrAhead) {
			t.Fatalf("%s behind: the disk copy gave %v", behind, errRead)
		}
	}
}

// A redirect is followed only to the same host over https: one to another origin, and one to the same host over
// plain http, answer as the redirect itself (http_status 302), and the other origin is never asked.
func TestFiguresRedirectOnlyToTheSameHostOverHTTPS(t *testing.T) {
	fixture, _ := loadFiguresFixture(t)
	other := newFiguresStandIn(t, fixture.Entries, "ds-elsewhere", fixture.Generated)
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.EntriesURL()+"?"+r.URL.RawQuery, http.StatusFound)
	}))
	t.Cleanup(elsewhere.Close)
	_, err := FetchFigures(context.Background(), elsewhere.Client(), elsewhere.URL+pdentries.Path, nil, "provimux/test", figuresTestNow, 5*time.Second)
	figuresRefusal(t, err, FailureHTTP, http.StatusFound)
	if n := len(other.Requests()); n != 0 {
		t.Fatalf("the other origin was asked %d times", n)
	}

	page := figuresEnvelope(t, fixture.Version, fixture.Generated, fixture.Entries)
	moved := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pdentries.Path {
			http.Redirect(w, r, "/moved"+pdentries.Path+"?"+r.URL.RawQuery, http.StatusFound)
			return
		}
		_, _ = w.Write(page)
	}
	plain := httptest.NewServer(http.HandlerFunc(moved))
	t.Cleanup(plain.Close)
	_, err = FetchFigures(context.Background(), plain.Client(), plain.URL+pdentries.Path, nil, "provimux/test", figuresTestNow, 5*time.Second)
	figuresRefusal(t, err, FailureHTTP, http.StatusFound)

	secure := httptest.NewTLSServer(http.HandlerFunc(moved))
	t.Cleanup(secure.Close)
	result, err := FetchFigures(context.Background(), secure.Client(), secure.URL+pdentries.Path, nil, "provimux/test", figuresTestNow, 5*time.Second)
	if err != nil || len(result.Document.Summaries) != len(fixture.Entries) {
		t.Fatalf("the same host over https: %v", err)
	}

	// Another origin over https (another port on the same address, whose certificate the client trusts as it trusts
	// the first's) answers as the redirect itself, and is never asked.
	var asked atomic.Int32
	otherSecure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		_, _ = w.Write(page)
	}))
	t.Cleanup(otherSecure.Close)
	away := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, otherSecure.URL+pdentries.Path+"?"+r.URL.RawQuery, http.StatusFound)
	}))
	t.Cleanup(away.Close)
	_, err = FetchFigures(context.Background(), away.Client(), away.URL+pdentries.Path, nil, "provimux/test", figuresTestNow, 5*time.Second)
	figuresRefusal(t, err, FailureHTTP, http.StatusFound)
	if n := asked.Load(); n != 0 {
		t.Fatalf("another origin over https was asked %d times", n)
	}
}

// A page of exactly 8 MB is read; one of 8 MB and one byte is refused. Both are whole JSON (the padding is
// whitespace after it), so the size check decides and not the decoder.
func TestFiguresPageOfEightMegabytes(t *testing.T) {
	fixture, _ := loadFiguresFixture(t)
	page := figuresEnvelope(t, fixture.Version, fixture.Generated, fixture.Entries)
	for _, size := range []int{maxFiguresPageBytes, maxFiguresPageBytes + 1} {
		body := append(append([]byte(nil), page...), bytes.Repeat([]byte(" "), size-len(page))...)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
		result, err := FetchFigures(context.Background(), server.Client(), server.URL+pdentries.Path, nil, "provimux/test", figuresTestNow, 10*time.Second)
		server.Close()
		if size == maxFiguresPageBytes {
			if err != nil || len(result.Document.Summaries) != len(fixture.Entries) {
				t.Fatalf("exactly 8 MB: %v", err)
			}
			continue
		}
		figuresRefusal(t, err, FailureResponse, 0)
		if result.Document != nil || !strings.Contains(err.Error(), "larger than 8 MB") {
			t.Fatalf("8 MB and one byte: %v", err)
		}
	}
}

// The same entry on two pages is refused, also when every count adds up.
func TestFiguresSameEntryOnTwoPages(t *testing.T) {
	fixture, _ := loadFiguresFixture(t)
	server := newFiguresStandIn(t, figuresVolume(t, 450), fixture.Version, fixture.Generated)
	var first any
	server.SetPage(func(offset int, body []byte) (int, []byte) {
		var page map[string]any
		if err := json.Unmarshal(body, &page); err != nil {
			return 0, nil
		}
		data := page["data"].([]any)
		if offset == 0 {
			first = data[0]
			return 0, nil
		}
		data[len(data)-1] = first // page 1 ends with page 0's first entry
		out, _ := json.Marshal(page)
		return http.StatusOK, out
	})
	result, err := fetchFiguresFrom(server, nil)
	figuresRefusal(t, err, FailureResponse, 0)
	if result.Document != nil || !strings.Contains(err.Error(), "on two pages") || len(server.Requests()) != 2 {
		t.Fatalf("%v after %d requests", err, len(server.Requests()))
	}
}

// The same entry on a page that answers 200 and on a held page that answers 304 is refused too: the 304 page's
// entries are the held ones, and one of them is already on this fetch's earlier page.
func TestFiguresSameEntryOnANewPageAndAHeldOne(t *testing.T) {
	fixture, _ := loadFiguresFixture(t)
	server := newFiguresStandIn(t, figuresVolume(t, 450), fixture.Version, fixture.Generated)
	var second any
	server.SetPage(func(offset int, body []byte) (int, []byte) {
		if offset == FiguresPageLimit && second == nil {
			var page map[string]any
			if json.Unmarshal(body, &page) == nil {
				second = page["data"].([]any)[0] // page 1's first entry, as held
			}
		}
		return 0, nil
	})
	seed, err := fetchFiguresFrom(server, nil)
	if err != nil || len(seed.Document.Summaries) != 450 || second == nil {
		t.Fatalf("seed: %v", err)
	}
	server.SetPage(func(offset int, body []byte) (int, []byte) {
		if offset != 0 {
			return 0, nil // pages 1 and 2 are as held: 304
		}
		var page map[string]any
		if err := json.Unmarshal(body, &page); err != nil {
			return 0, nil
		}
		data := page["data"].([]any)
		data[len(data)-1] = second // page 0 changed: it ends with page 1's first entry
		out, _ := json.Marshal(page)
		return http.StatusOK, out
	})
	before := len(server.Requests())
	result, err := fetchFiguresFrom(server, seed.Document)
	figuresRefusal(t, err, FailureResponse, 0)
	if result.Document != nil || !strings.Contains(err.Error(), "on two pages") || len(server.Requests())-before != 2 {
		t.Fatalf("%v after %d requests", err, len(server.Requests())-before)
	}
	if len(seed.Document.Summaries) != 450 {
		t.Fatal("the held document was changed")
	}
}
