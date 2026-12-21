package main

import (
	"context"
	"database/sql"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestUndoLatestCareLog(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "hjem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	child, err := db.saveItem(t.Context(), item{Name: "Sam", Kind: "Child"})
	if err != nil {
		t.Fatal(err)
	}
	otherChild, err := db.saveItem(t.Context(), item{Name: "Taylor", Kind: "Child"})
	if err != nil {
		t.Fatal(err)
	}
	handler := newApp(db, time.UTC).routes()
	request := func(method, path string, fields url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(fields.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	fields := url.Values{"item": {strconv.FormatInt(child, 10)}, "kind": {"Feeding"}}
	first := request(http.MethodPost, "/quick-add", fields)
	firstCookies := first.Result().Cookies()
	fields.Set("kind", "Wet diaper")
	last := request(http.MethodPost, "/quick-add", fields, firstCookies...)
	if first.Code != http.StatusSeeOther || last.Code != http.StatusSeeOther {
		t.Fatalf("care saves failed: %d, %d", first.Code, last.Code)
	}
	cookies := last.Result().Cookies()
	location := last.Header().Get("Location")
	saved := request(http.MethodGet, location, nil, cookies...)
	if !strings.Contains(saved.Body.String(), `action="/quick-add/undo"`) {
		t.Fatal("the latest save did not offer Undo")
	}
	firstID := strings.TrimPrefix(first.Header().Get("Location"), "/quick-add?saved=")
	lastID := strings.TrimPrefix(location, "/quick-add?saved=")
	for _, eventID := range []string{firstID, lastID} {
		args := url.Values{"event": {eventID}}
		got := request(http.MethodPost, "/quick-add/undo", args)
		if got.Code != http.StatusConflict {
			t.Fatalf("undo without a matching cookie returned %d", got.Code)
		}
	}
	stale := request(http.MethodPost, "/quick-add/undo", url.Values{"event": {firstID}}, cookies...)
	if stale.Code != http.StatusConflict {
		t.Fatalf("undo of earlier event returned %d", stale.Code)
	}
	previous := request(http.MethodPost, "/quick-add/undo", url.Values{"event": {firstID}}, firstCookies...)
	if previous.Code != http.StatusConflict {
		t.Fatalf("replaced undo token returned %d", previous.Code)
	}
	undone := request(http.MethodPost, "/quick-add/undo", url.Values{"event": {lastID}}, cookies...)
	if undone.Code != http.StatusSeeOther || undone.Header().Get("Location") != "/quick-add?undone=1" {
		t.Fatalf("undo did not return to Children: %d %s", undone.Code, undone.Header().Get("Location"))
	}
	id, _ := strconv.ParseInt(lastID, 10, 64)
	if _, err := db.getEvent(t.Context(), id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("undone event still present: %v", err)
	}
	id, _ = strconv.ParseInt(firstID, 10, 64)
	if _, err := db.getEvent(t.Context(), id); err != nil {
		t.Fatalf("earlier event was affected: %v", err)
	}

	for _, invalidation := range []string{"edit", "expiration"} {
		t.Run(invalidation, func(t *testing.T) {
			saved := request(http.MethodPost, "/quick-add", fields)
			savedURL := saved.Header().Get("Location")
			id, err := strconv.ParseInt(strings.TrimPrefix(savedURL, "/quick-add?saved="), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			if invalidation == "edit" {
				edited := request(http.MethodPost, "/events/"+strconv.FormatInt(id, 10), url.Values{
					"item": {strconv.FormatInt(otherChild, 10)}, "kind": {"Bath"}, "when": {"2025-01-02T12:00"},
				})
				if edited.Code != http.StatusSeeOther {
					t.Fatalf("edit returned %d", edited.Code)
				}
			} else if _, err := db.ExecContext(t.Context(), `UPDATE care_undo SET expires_at = ? WHERE event_id = ?`, time.Now().Unix()-1, id); err != nil {
				t.Fatal(err)
			}
			cookies := saved.Result().Cookies()
			confirmation := request(http.MethodGet, savedURL, nil, cookies...)
			if strings.Contains(confirmation.Body.String(), `action="/quick-add/undo"`) {
				t.Fatal("invalid Undo still offered on reload")
			}
			selected := strconv.FormatInt(otherChild, 10)
			rejected := request(http.MethodPost, "/quick-add/undo", url.Values{
				"event": {strconv.FormatInt(id, 10)}, "child": {selected},
			}, cookies...)
			if rejected.Code != http.StatusConflict || !strings.Contains(rejected.Body.String(), `value="`+selected+`" selected>Taylor`) {
				t.Fatalf("invalid Undo did not reject and preserve child selection: %d", rejected.Code)
			}
			if _, err := db.getEvent(t.Context(), id); err != nil {
				t.Fatalf("invalid Undo removed the event: %v", err)
			}
		})
	}
}

func TestTimelineKeywordSearch(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "hjem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := 0; i <= pageSize; i++ {
		if _, err := db.saveEvent(t.Context(), event{Kind: "Service", Title: "Match", Notes: "oil filter"}, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.saveEvent(t.Context(), event{Kind: "Service", Title: "Unrelated entry"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.saveEvent(t.Context(), event{Kind: "Feeding", Title: "Bottle", Reading: "90 mL"}, false); err != nil {
		t.Fatal(err)
	}
	handler := newApp(db, time.UTC).routes()
	for _, tc := range []struct {
		path, pagination string
		count            int
	}{
		{"/?kind=Service&q=OIL+FILTER", "Older events", pageSize},
		{"/?kind=Service&q=OIL+FILTER&page=2", "Newer events", 1},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, tc.path, nil))
		body := html.UnescapeString(response.Body.String())
		if response.Code != http.StatusOK || strings.Count(body, "<strong>Match</strong>") != tc.count ||
			strings.Contains(body, "Unrelated entry") || !strings.Contains(body, tc.pagination) ||
			!strings.Contains(body, "q=OIL+FILTER") {
			t.Fatalf("unexpected search results at %s (status %d)", tc.path, response.Code)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/?q=90+ml", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "90 mL") ||
		strings.Contains(response.Body.String(), "Unrelated entry") {
		t.Fatalf("unexpected search results for reading (status %d)", response.Code)
	}
}

func TestChildrenTabCanBeDisabled(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "hjem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	child, err := db.saveItem(t.Context(), item{Name: "Sam", Kind: "Child"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.saveEvent(t.Context(), event{
		ItemID: sql.NullInt64{Int64: child, Valid: true}, Kind: "Feeding", Title: "Existing feed",
	}, false); err != nil {
		t.Fatal(err)
	}
	app := newApp(db, time.UTC)
	app.hideChildren = true
	handler := app.routes()

	timeline := httptest.NewRecorder()
	handler.ServeHTTP(timeline, httptest.NewRequest(http.MethodGet, "/items/"+strconv.FormatInt(child, 10), nil))
	if body := timeline.Body.String(); timeline.Code != http.StatusOK ||
		strings.Contains(body, `href="/quick-add"`) || !strings.Contains(body, "Existing feed") {
		t.Fatalf("expected hidden tab and preserved item history: %d %s", timeline.Code, body)
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(method, "/quick-add", nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("disabled Children page: %s returned %d", method, response.Code)
		}
	}
}

func TestQuickAddRepeatLogging(t *testing.T) {
	ctx := context.Background()
	db, err := openStore(filepath.Join(t.TempDir(), "hjem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.saveItem(ctx, item{Name: "Sam", Kind: "child"})
	if err != nil {
		t.Fatal(err)
	}
	itemID := strconv.FormatInt(id, 10)
	if _, err := db.saveItem(ctx, item{Name: "Alex", Kind: "Child"}); err != nil {
		t.Fatal(err)
	}
	adultID, err := db.saveItem(ctx, item{Name: "Parent", Kind: "Person"})
	if err != nil {
		t.Fatal(err)
	}
	handler := newApp(db, time.UTC).routes()

	req := httptest.NewRequest(http.MethodPost, "/quick-add", strings.NewReader(
		url.Values{"item": {strconv.FormatInt(adultID, 10)}, "kind": {"Feeding"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rejected := httptest.NewRecorder()
	handler.ServeHTTP(rejected, req)
	if rejected.Code != http.StatusConflict || strings.Contains(rejected.Body.String(), ">Parent</option>") {
		t.Fatalf("Children must exclude other item types even on direct submission: %s", rejected.Body)
	}

	var remembered *http.Cookie
	for _, tc := range []struct{ kind, when string }{
		{"Feeding", "2026-12-18T09:30"},
		{"Wet diaper", ""},
		{"Wet + dirty diaper", ""},
	} {
		form := url.Values{"item": {itemID}, "kind": {tc.kind}, "when": {tc.when}}
		req := httptest.NewRequest(http.MethodPost, "/quick-add", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		post := httptest.NewRecorder()
		started := time.Now().Unix()
		handler.ServeHTTP(post, req)
		location := post.Header().Get("Location")
		if post.Code != http.StatusSeeOther || !strings.HasPrefix(location, "/quick-add?saved=") {
			t.Fatalf("quick add: status %d, location %q", post.Code, location)
		}
		cookies := post.Result().Cookies()
		remembered = nil
		for _, cookie := range cookies {
			if cookie.Name == quickAddItemCookie {
				remembered = cookie
				break
			}
		}
		if remembered == nil || remembered.Value != itemID || remembered.MaxAge <= 0 {
			t.Fatalf("expected persistent selected item cookie, got %v", cookies)
		}
		eventID, err := strconv.ParseInt(strings.TrimPrefix(location, "/quick-add?saved="), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := db.getEvent(ctx, eventID)
		if err != nil || saved.Kind != tc.kind || saved.ItemID.Int64 != id {
			t.Fatalf("unexpected event: %+v, %v", saved, err)
		}
		if tc.when == "" {
			if saved.OccurredAt < started || saved.OccurredAt > time.Now().Unix() {
				t.Fatalf("default timestamp was not the submission time: %d", saved.OccurredAt)
			}
		} else if want, _ := time.Parse(localTime, tc.when); saved.OccurredAt != want.Unix() {
			t.Fatalf("timestamp %d, want %d", saved.OccurredAt, want.Unix())
		}

		req = httptest.NewRequest(http.MethodGet, location, nil)
		req.AddCookie(remembered)
		get := httptest.NewRecorder()
		handler.ServeHTTP(get, req)
		body := html.UnescapeString(get.Body.String())
		if get.Code != http.StatusOK ||
			!strings.Contains(body, `value="`+itemID+`" selected`) ||
			!strings.Contains(body, `name="kind" value="`+tc.kind+`"`) ||
			!strings.Contains(body, "Logged <strong>"+tc.kind+"</strong> for Sam") ||
			!strings.Contains(body, time.Unix(saved.OccurredAt, 0).UTC().Format(time.RFC3339)) ||
			!strings.Contains(body, `name="when" value=""`) ||
			!strings.Contains(body, `data-care-summary="`+itemID+`">`) {
			t.Fatalf("missing confirmation, selection, or reset timestamp: %s", body)
		}
		if tc.when == "" && (!strings.Contains(body, "Diaper changes today:") || !strings.Contains(body, tc.kind+" · <time") || !strings.Contains(body, "just now")) {
			t.Fatalf("latest diaper change missing from today's summary: %s", body)
		}
		day := time.Unix(saved.OccurredAt, 0).UTC().Format(time.DateOnly)
		req = httptest.NewRequest(http.MethodGet, "/quick-add?date="+day, nil)
		req.AddCookie(remembered)
		dayPage := httptest.NewRecorder()
		handler.ServeHTTP(dayPage, req)
		_, history, found := strings.Cut(dayPage.Body.String(), `id="care-timeline-heading"`)
		if !found || !strings.Contains(history, `data-care-history="`+itemID+`">`) ||
			!strings.Contains(history, `/events/`+strconv.FormatInt(eventID, 10)+`/edit`) ||
			!strings.Contains(history, time.Unix(saved.OccurredAt, 0).UTC().Format(time.RFC3339)) {
			t.Fatalf("saved event missing from its care day: %s", dayPage.Body)
		}
	}

	req = httptest.NewRequest(http.MethodGet, "/quick-add", nil)
	req.AddCookie(remembered)
	get := httptest.NewRecorder()
	handler.ServeHTTP(get, req)
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), `value="`+itemID+`" selected`) {
		t.Fatal("quick add did not remember the selection on a fresh visit")
	}
}

func TestFeedingDetailsKeepOneEventPerFeed(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "hjem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	child, err := db.saveItem(t.Context(), item{Name: "Sam", Kind: "Child"})
	if err != nil {
		t.Fatal(err)
	}
	handler := newApp(db, time.UTC).routes()
	post := func(fields url.Values, when string) *httptest.ResponseRecorder {
		t.Helper()
		fields.Set("item", strconv.FormatInt(child, 10))
		fields.Set("when", "2024-02-02T"+when)
		req := httptest.NewRequest(http.MethodPost, "/quick-add", strings.NewReader(fields.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	for _, tc := range []struct {
		fields        url.Values
		when, reading string
	}{
		{url.Values{"feeding": {"bottle"}, "bottle_amount": {"2,5"}, "bottle_unit": {"oz"}}, "07:00", "Bottle · 2.5 fl oz"},
		{url.Values{"feeding": {"nursing"}, "nursing_side": {"Both"}}, "07:30", "Nursing · Both"},
		{url.Values{"feeding": {"bottle"}}, "06:55", "Bottle"},
		{url.Values{"kind": {"Feeding"}, "bottle_amount": {"invalid"}}, "06:50", ""},
	} {
		saved := post(tc.fields, tc.when)
		if saved.Code != http.StatusSeeOther {
			t.Fatalf("feed at %s was not saved: %s", tc.when, saved.Body)
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(saved.Header().Get("Location"), "/quick-add?saved="), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		value, err := db.getEvent(t.Context(), id)
		if err != nil || value.Kind != "Feeding" || value.Reading != tc.reading {
			t.Fatalf("unexpected saved feed at %s: %+v, %v", tc.when, value, err)
		}
	}
	invalid := post(url.Values{"feeding": {"bottle"}, "bottle_amount": {"-1"}, "bottle_unit": {"ml"}}, "08:00")
	if body := invalid.Body.String(); invalid.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "Enter a positive bottle amount") || !strings.Contains(body, `class="feeding-details" open`) {
		t.Fatalf("expected amount feedback with details still open: %s", body)
	}

	review := httptest.NewRecorder()
	handler.ServeHTTP(review, httptest.NewRequest(http.MethodGet, "/quick-add?date=2024-02-02", nil))
	summary, timeline, found := strings.Cut(review.Body.String(), `id="care-timeline-heading"`)
	if review.Code != http.StatusOK || !found || !strings.Contains(summary, "Nursing · Both") ||
		!strings.Contains(summary, "Feeds: 4") || !strings.Contains(timeline, "Bottle · 2.5 fl oz") ||
		!strings.Contains(timeline, "Nursing · Both") || strings.Count(timeline, `aria-label="Edit event: Feeding at`) != 4 {
		t.Fatalf("expected four feeds and their details in the day review: %s", review.Body)
	}
}

func TestCareViewsUseActivityTime(t *testing.T) {
	ctx := context.Background()
	db, err := openStore(filepath.Join(t.TempDir(), "hjem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	child, err := db.saveItem(ctx, item{Name: "Sam", Kind: "Child"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.saveItem(ctx, item{Name: "Alex", Kind: "Child"})
	if err != nil {
		t.Fatal(err)
	}
	// Midnight in the app's time zone rather than midnight UTC.
	loc := time.FixedZone("Local", -5*60*60)
	midnight := time.Date(2026, time.December, 18, 0, 0, 0, 0, loc).Unix()
	now := midnight + 3600
	for _, entry := range []struct {
		itemID, offset int64
		kind           string
	}{
		{child, 900, "Feeding"},
		{child, -1, "Feeding"}, // Added later, but occurred yesterday.
		{child, 0, "feeding"},
		{child, 3601, "Feeding"}, // Future entry.
		{child, 300, "Wet diaper"},
		{child, 600, "Dirty diaper"},
		{child, 700, "Wet + dirty diaper"},
		{child, 1200, "Sleep started"},
		{child, 1200, "Woke up"}, // Same recorded time; newest entry wins.
		{other, 1800, "Feeding"},
		{child, 400, "bath"},
		{child, -2, "Bath"},
		{child, -3, "Bath"},
		{child, 3602, "Note"},
	} {
		_, err := db.saveEvent(ctx, event{
			ItemID: sql.NullInt64{Int64: entry.itemID, Valid: true},
			Kind:   entry.kind, OccurredAt: midnight + entry.offset,
		}, false)
		if err != nil {
			t.Fatal(err)
		}
	}

	summaries, err := db.careSummaries(ctx, midnight, now)
	if err != nil {
		t.Fatal(err)
	}
	summary := summaries[child]
	if summary.Feeding == nil || summary.Feeding.Today != 2 || summary.Feeding.OccurredAt != midnight+900 {
		t.Fatalf("unexpected feeding summary: %+v", summary.Feeding)
	}
	if summary.Diaper == nil || summary.Diaper.Today != 3 || summary.Diaper.Kind != "Wet + dirty diaper" {
		t.Fatalf("unexpected diaper summary: %+v", summary.Diaper)
	}
	if summary.Sleep == nil || summary.Sleep.Asleep || summary.Sleep.Since != midnight+1200 ||
		!summary.Sleep.PreviousDuration.Valid || summary.Sleep.PreviousDuration.Int64 != 0 {
		t.Fatalf("unexpected sleep summary: %+v", summary.Sleep)
	}
	if summary := summaries[other]; summary.Feeding == nil || summary.Feeding.Today != 1 || summary.Diaper != nil {
		t.Fatalf("unexpected summary for second child: %+v", summary)
	}

	history, err := db.careEventsForDay(ctx, midnight, midnight+24*3600)
	if err != nil {
		t.Fatal(err)
	}
	wantKinds := []string{"Feeding", "Woke up", "Sleep started", "Feeding", "Wet + dirty diaper", "Dirty diaper", "bath", "Wet diaper", "feeding"}
	if got := history[child]; len(got) != len(wantKinds) {
		t.Fatalf("got %d recent entries, want %d: %+v", len(got), len(wantKinds), got)
	}
	for i, activity := range history[child] {
		if activity.ItemID.Int64 != child || activity.Kind != wantKinds[i] {
			t.Fatalf("unexpected recent care entry at %d: %+v", i, activity)
		}
	}
	if got := history[other]; len(got) != 1 || got[0].OccurredAt != midnight+1800 {
		t.Fatalf("unexpected recent care for second child: %+v", got)
	}
}

func TestChildrenShowsSleepAndAwakeDurations(t *testing.T) {
	ctx := context.Background()
	db, err := openStore(filepath.Join(t.TempDir(), "hjem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	child, err := db.saveItem(ctx, item{Name: "Sam", Kind: "Child"})
	if err != nil {
		t.Fatal(err)
	}
	handler := newApp(db, time.UTC).routes()
	// These recorded times cross midnight, regardless of when they are entered.
	midnight := time.Date(2024, time.January, 2, 0, 0, 0, 0, time.UTC)
	for _, step := range []struct {
		kind      string
		offset    time.Duration
		status    string
		completed string
	}{
		{"Woke up", 5 * time.Minute, "Awake since", ""},
		{"sleep started", -70 * time.Minute, "Awake since", "Last sleep: 1 hr 15 min"},
		{"Sleep started", 23 * time.Minute, "Asleep since", "Last awake stretch: 18 min"},
		{"Sleep started", 25 * time.Minute, "Asleep since", ""},
	} {
		_, err := db.saveEvent(ctx, event{
			ItemID: sql.NullInt64{Int64: child, Valid: true},
			Kind:   step.kind, OccurredAt: midnight.Add(step.offset).Unix(),
		}, false)
		if err != nil {
			t.Fatal(err)
		}
		page := httptest.NewRecorder()
		handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/quick-add", nil))
		body := page.Body.String()
		if page.Code != http.StatusOK || !strings.Contains(body, step.status) {
			t.Fatalf("after %s: wanted %q, got status %d: %s", step.kind, step.status, page.Code, body)
		}
		if step.completed != "" {
			if !strings.Contains(body, step.completed) {
				t.Fatalf("after %s: missing %q: %s", step.kind, step.completed, body)
			}
		} else if strings.Contains(body, "Last sleep:") || strings.Contains(body, "Last awake stretch:") {
			t.Fatalf("after %s: unexpected completed duration: %s", step.kind, body)
		}
	}
}

func TestChildrenReviewsFullLocalCareDay(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "hjem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	child, err := db.saveItem(ctx, item{Name: "Sam", Kind: "Child"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.saveItem(ctx, item{Name: "Alex", Kind: "Child"})
	if err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2024, time.March, 10, 0, 0, 0, 0, loc)
	next := day.AddDate(0, 0, 1)
	record := func(id int64, kind string, when time.Time) {
		t.Helper()
		if _, err := db.saveEvent(ctx, event{
			ItemID: sql.NullInt64{Int64: id, Valid: true}, Kind: kind, OccurredAt: when.Unix(),
		}, false); err != nil {
			t.Fatal(err)
		}
	}
	record(child, "Sleep started", day.Add(-30*time.Minute))
	record(child, "Woke up", day.Add(150*time.Minute)) // 3:30 AM after clocks moved forward.
	for minute := range 12 {
		record(child, "Feeding", day.Add(6*time.Hour+time.Duration(minute)*time.Minute))
	}
	record(child, "Wet + dirty diaper", day.Add(12*time.Hour))
	record(child, "Sleep started", next.Add(-30*time.Minute))
	record(child, "Woke up", next.Add(75*time.Minute))
	record(child, "Feeding", next)
	record(other, "Feeding", day)

	handler := newApp(db, loc).routes()
	req := httptest.NewRequest(http.MethodGet, careDayURL(day.Format(time.DateOnly), child), nil)
	req.AddCookie(&http.Cookie{Name: quickAddItemCookie, Value: strconv.FormatInt(other, 10)})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	body := response.Body.String()
	for _, want := range []string{
		`id="care-day-heading">Sun, Mar 10, 2024`,
		`value="2024-03-10"`, `date=2024-03-09`, `date=2024-03-11`,
		`data-care-summary="` + strconv.FormatInt(child, 10) + `">`,
		`data-care-summary="` + strconv.FormatInt(other, 10) + `" hidden`,
		"Feeds: 12", "Diaper changes: 1",
		"Asleep · 2 hr 30 min", "Started before this day",
		"Asleep · 30 min", "Continued into the next day",
		`name="when" value=""`,
	} {
		if response.Code != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("status %d, missing %q in review:\n%s", response.Code, want, body)
		}
	}
	_, timeline, _ := strings.Cut(body, `id="care-timeline-heading"`)
	_, selected, _ := strings.Cut(timeline, `data-care-history="`+strconv.FormatInt(child, 10)+`">`)
	selected, _, _ = strings.Cut(selected, "</ol>")
	if total := strings.Count(selected, `aria-label="Edit event:`); total != 15 {
		t.Fatalf("expected all 15 care entries for the chosen child and day, got %d:\n%s", total, timeline)
	}
	badDate := httptest.NewRecorder()
	handler.ServeHTTP(badDate, httptest.NewRequest(http.MethodGet, "/quick-add?date=9999-01-01", nil))
	if badDate.Code != http.StatusBadRequest || !strings.Contains(badDate.Body.String(), `id="care-day-heading">Today`) {
		t.Fatalf("invalid review date must fall back to Today, got %d: %s", badDate.Code, badDate.Body)
	}
}

func TestLANItemForm(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "hjem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	handler := newApp(db, time.UTC).routes()
	// 192.0.2.0/24 is documentation-only space (RFC 5737); any origin works here.
	const lanOrigin = "http://192.0.2.10:8765"

	form := httptest.NewRecorder()
	handler.ServeHTTP(form, httptest.NewRequest(http.MethodGet, lanOrigin+"/items/new", nil))
	if form.Code != http.StatusOK || form.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatalf("item form: status %d, referrer policy %q", form.Code, form.Header().Get("Referrer-Policy"))
	}

	for _, tc := range []struct {
		name   string
		origin string
		status int
	}{
		{"same origin", lanOrigin, http.StatusSeeOther},
		{"foreign origin", "http://other.example", http.StatusForbidden},
		{"opaque origin", "null", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Browsers can omit Sec-Fetch-Site on plain HTTP LAN requests.
			request := httptest.NewRequest(http.MethodPost, lanOrigin+"/items", strings.NewReader("name=Sam&kind=Person"))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			request.Header.Set("Origin", tc.origin)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("got status %d, want %d: %s", response.Code, tc.status, response.Body)
			}
		})
	}
}

func TestSidebarGroupingAndPinning(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "hjem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	handler := newApp(db, time.UTC).routes()

	post := func(path, form string, want int) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("POST %s: got %d, want %d: %s", path, response.Code, want, response.Body)
		}
		return response.Header().Get("Location")
	}
	get := func(path string) string {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: got %d, want 200: %s", path, response.Code, response.Body)
		}
		return response.Body.String()
	}

	post("/items", "name=Zoe&kind=Person", http.StatusSeeOther)
	post("/items", "name=Sam&kind=Person", http.StatusSeeOther)
	post("/items", "name=Home&kind=House", http.StatusSeeOther)
	if location := post("/items/1/pin", "action=pin&return=%2F%3Fkind%3DNote", http.StatusSeeOther); location != "/?kind=Note" {
		t.Fatalf("pin should return to the filtered timeline, got %q", location)
	}
	post("/items/3/pin", "action=pin", http.StatusSeeOther)

	const favoritesHeading = `<summary>Favorites</summary>`
	const personHeading = `<summary>Person</summary>`
	assertGroupOrder := func(page, heading, first, second string) {
		t.Helper()
		_, afterHeading, found := strings.Cut(page, heading)
		group, _, _ := strings.Cut(afterHeading, "</details>")
		firstIndex, secondIndex := strings.Index(group, first), strings.Index(group, second)
		if !found || firstIndex == -1 || secondIndex <= firstIndex {
			t.Fatalf("expected %q before %q in %s: %s", first, second, heading, group)
		}
	}
	page := get("/")
	assertGroupOrder(page, favoritesHeading, ">Home</a>", ">Zoe</a>")
	assertGroupOrder(page, personHeading, ">Sam</a>", ">Zoe</a>")
	if strings.Index(page, favoritesHeading) >= strings.Index(page, `<summary>House</summary>`) {
		t.Fatal("expected Favorites above the type groups")
	}
	if !strings.Contains(page, `aria-label="Unpin Zoe"`) || !strings.Contains(page, `aria-label="Pin Sam"`) {
		t.Fatal("expected direct pin and unpin controls in the sidebar")
	}
	if !strings.Contains(page, `<details data-group="Person" open>`) {
		t.Fatal("expected collapsible groups in the sidebar")
	}

	form := get("/events/new?item=1")
	favorites := strings.Index(form, `<optgroup label="Favorites"`)
	people := strings.Index(form, `<optgroup label="Person">`)
	chosen := `<option value="1" selected>Zoe</option>`
	if favorites == -1 || people <= favorites ||
		!strings.Contains(form[favorites:people], `<option value="1">Zoe</option>`) ||
		!strings.Contains(form[people:], chosen) || strings.Count(form, " selected>") != 1 {
		t.Fatal("expected Zoe in both Favorites and Person, with her Person option selected")
	}

	if location := post("/items/1/pin", "action=unpin&return=%2F%2Fexample.com", http.StatusSeeOther); location != "/items/1" {
		t.Fatalf("unpin should reject a nonlocal redirect, got %q", location)
	}
	page = get("/")
	assertGroupOrder(page, personHeading, ">Sam</a>", ">Zoe</a>")
	if strings.Count(page, ">Zoe</a>") != 1 || !strings.Contains(page, `aria-label="Pin Zoe"`) {
		t.Fatal("unpin should remove Zoe from Favorites and leave her in Person")
	}
	post("/items/3/pin", "action=unpin", http.StatusSeeOther)
	if page = get("/"); strings.Contains(page, favoritesHeading) {
		t.Fatal("empty Favorites group should be hidden")
	}
	post("/items/2/pin", "action=nope", http.StatusBadRequest)

	post("/items/2/pin", "action=pin", http.StatusSeeOther)
	page = get("/items/2")
	if !strings.Contains(page, `name="action" value="unpin"`) {
		t.Fatal("expected an Unpin button on a pinned item's timeline")
	}
}

func TestRelationshipsOnExistingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hjem.db")
	legacy, err := connect(path, "rwc")
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacy.Exec(schema + `
		INSERT INTO items(name, kind, notes) VALUES ('Sam', 'Person', ''), ('Home', 'House', ''), ('Shed', 'House', '');
		INSERT INTO events(item_id, kind, occurred_at, title, notes, reading) VALUES (1, 'Note', 0, 'Existing event', '', '');
		PRAGMA user_version = 1;
	`)
	legacy.Close()
	if err != nil {
		t.Fatal(err)
	}
	db, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	handler := newApp(db, time.UTC).routes()

	request := func(method, path, form string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, response.Code, want, response.Body)
		}
		return response.Body.String()
	}

	request("POST", "/items/1/relationships", "kind=Lives+in&target=2", http.StatusSeeOther)
	request("POST", "/items/1/relationships", "kind=lives+in&target=2", http.StatusConflict)
	request("POST", "/items/1/relationships", "kind=Lives+in&target=1", http.StatusUnprocessableEntity)
	request("POST", "/items/2/delete", "confirm=yes", http.StatusConflict)
	request("POST", "/items/2/archive", "action=archive", http.StatusSeeOther)
	request("POST", "/items/1/relationships", "kind=Visits&target=2", http.StatusConflict)
	request("POST", "/items/3/relationships/1/delete", "", http.StatusNotFound)

	person := request("GET", "/items/1", "", http.StatusOK)
	home := request("GET", "/items/2", "", http.StatusOK)
	link := "Sam → Lives in → Home"
	if !strings.Contains(person, "Existing event") || !strings.Contains(person, link) || !strings.Contains(home, link) {
		t.Fatal("expected the existing event and a relationship shown on both timelines")
	}
	request("POST", "/items/2/relationships/1/delete", "", http.StatusSeeOther)
	person = request("GET", "/items/1", "", http.StatusOK)
	if strings.Contains(person, link) {
		t.Fatal("relationship still visible after removal")
	}

	request("POST", "/items/1/archive", "action=archive", http.StatusSeeOther)
	edit := request("GET", "/events/1/edit", "", http.StatusOK)
	if !strings.Contains(edit, `<option value="1" selected>Sam (archived)</option>`) {
		t.Fatal("editing an existing event should retain its archived item")
	}
	newEvent := request("GET", "/events/new", "", http.StatusOK)
	if strings.Contains(newEvent, "Sam") || !strings.Contains(newEvent, `<option value="0" selected>Household only</option>`) {
		t.Fatal("new events should omit archived items and default to Household only")
	}
}
