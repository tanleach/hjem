package main

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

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
		if len(cookies) != 1 || cookies[0].Value != itemID || cookies[0].MaxAge <= 0 {
			t.Fatalf("expected persistent selected item cookie, got %v", cookies)
		}
		remembered = cookies[0]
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
		body := get.Body.String()
		if get.Code != http.StatusOK ||
			!strings.Contains(body, `value="`+itemID+`" selected`) ||
			!strings.Contains(body, "Logged <strong>"+tc.kind+"</strong> for Sam") ||
			!strings.Contains(body, time.Unix(saved.OccurredAt, 0).UTC().Format(time.RFC3339)) ||
			!strings.Contains(body, `name="when" value=""`) ||
			!strings.Contains(body, `data-care-summary="`+itemID+`">`) {
			t.Fatalf("missing confirmation, selection, or reset timestamp: %s", body)
		}
		if tc.when == "" && (!strings.Contains(body, "Diaper changes today:") || !strings.Contains(body, "Wet diaper · <time") || !strings.Contains(body, "just now")) {
			t.Fatalf("latest diaper change missing from today's summary: %s", body)
		}
		_, history, found := strings.Cut(body, `id="care-timeline-heading"`)
		if !found || !strings.Contains(history, `data-care-history="`+itemID+`">`) ||
			!strings.Contains(history, `/events/`+strconv.FormatInt(eventID, 10)+`/edit`) ||
			!strings.Contains(history, time.Unix(saved.OccurredAt, 0).UTC().Format(time.RFC3339)) {
			t.Fatalf("saved event missing from recent care: %s", body)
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
	if summary.Diaper == nil || summary.Diaper.Today != 2 || summary.Diaper.Kind != "Dirty diaper" {
		t.Fatalf("unexpected diaper summary: %+v", summary.Diaper)
	}
	if summary.Sleep == nil || summary.Sleep.Asleep || summary.Sleep.Since != midnight+1200 ||
		!summary.Sleep.PreviousDuration.Valid || summary.Sleep.PreviousDuration.Int64 != 0 {
		t.Fatalf("unexpected sleep summary: %+v", summary.Sleep)
	}
	if summary := summaries[other]; summary.Feeding == nil || summary.Feeding.Today != 1 || summary.Diaper != nil {
		t.Fatalf("unexpected summary for second child: %+v", summary)
	}

	history, err := db.recentCareEvents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantKinds := []string{"Feeding", "Woke up", "Sleep started", "Feeding", "Dirty diaper", "bath", "Wet diaper", "feeding", "Feeding", "Bath"}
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

func TestLANItemForm(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "hjem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	handler := newApp(db, time.UTC).routes()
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
