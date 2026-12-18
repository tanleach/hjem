package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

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
