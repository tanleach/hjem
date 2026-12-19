package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connectTestMCP(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	session, err := server.Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "hjem-test", Version: "1"}, nil)
	connection, err := client.Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { connection.Close() })
	return connection
}

func callTestMCP[T any](t *testing.T, session *mcp.ClientSession, name string, args any) T {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || result.IsError {
		t.Fatalf("%s: result %+v, error %v", name, result, err)
	}
	data, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestMCPHouseholdWorkflow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hjem.db")
	db, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	session := connectTestMCP(t, newMCPServer(db, location, true))
	if result, err := session.ListTools(t.Context(), nil); err != nil || len(result.Tools) != 9 {
		t.Fatalf("write tools: %+v, %v", result, err)
	}
	sam := callTestMCP[mcpItem](t, session, "add_item", addItemInput{RequestID: "child", Name: "Sam", Kind: "child"})
	samRetry := callTestMCP[mcpItem](t, session, "add_item", addItemInput{RequestID: "child", Name: "Sam", Kind: "Child"})
	if sam.ID == 0 || sam != samRetry || sam.Kind != "Child" {
		t.Fatalf("item creation or retry: %+v, %+v", sam, samRetry)
	}
	parent := callTestMCP[mcpItem](t, session, "add_item", addItemInput{RequestID: "parent", Name: "Sam", Kind: "Person"})
	furnace := callTestMCP[mcpItem](t, session, "add_item", addItemInput{RequestID: "furnace", Name: "Furnace", Kind: "HVAC"})
	duplicate, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "add_item", Arguments: addItemInput{RequestID: "duplicate", Name: "furnace", Kind: "hvac"},
	})
	if err != nil || !duplicate.IsError {
		t.Fatalf("unexpected duplicate creation result: %+v, %v", duplicate, err)
	}
	matches := callTestMCP[itemSearchResult](t, session, "search_items", itemSearchInput{Query: "sam", Limit: 1})
	otherMatches := callTestMCP[itemSearchResult](t, session, "search_items", itemSearchInput{Query: "sam", Limit: 1, Page: 2})
	if len(matches.Items) != 1 || len(otherMatches.Items) != 1 || !matches.HasMore || otherMatches.HasMore ||
		matches.Items[0].ID != sam.ID || otherMatches.Items[0].ID != parent.ID {
		t.Fatalf("ambiguous item search: %+v, %+v", matches, otherMatches)
	}

	callTestMCP[mcpEvent](t, session, "add_event", addEventInput{
		RequestID: "filter", ItemID: &furnace.ID, Kind: "Filter change", Notes: "fitted a MERV 13 filter",
	})
	events := callTestMCP[timelineSearchResult](t, session, "search_timeline", timelineSearchInput{Query: "MERV 13"})
	if len(events.Events) != 1 || events.Events[0].ItemID != furnace.ID {
		t.Fatalf("maintenance search: %+v", events)
	}

	wake := addEventInput{RequestID: "wake", ItemID: &sam.ID, Kind: "Woke up", OccurredAt: "2024-01-02T00:05:00-05:00"}
	wakeEvent := callTestMCP[mcpEvent](t, session, "add_event", wake)
	if retry := callTestMCP[mcpEvent](t, session, "add_event", wake); retry != wakeEvent || retry.OccurredAt != wake.OccurredAt {
		t.Fatalf("wake retry or time mismatch: %+v, %+v", retry, wakeEvent)
	}
	wake.Kind = "Feeding"
	conflict, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "add_event", Arguments: wake})
	if err != nil || !conflict.IsError {
		t.Fatalf("request ID reused with different arguments: %+v, %v", conflict, err)
	}
	callTestMCP[mcpEvent](t, session, "add_event", addEventInput{
		RequestID: "before", ItemID: &sam.ID, Kind: "Sleep started", OccurredAt: "2024-01-01T23:50:00-05:00",
	})
	callTestMCP[mcpEvent](t, session, "add_event", addEventInput{
		RequestID: "after", ItemID: &sam.ID, Kind: "Sleep started", OccurredAt: "2024-01-02T00:23:00-05:00",
	})

	events = callTestMCP[timelineSearchResult](t, session, "search_timeline", timelineSearchInput{ItemID: &sam.ID, From: "2024-01-02", Through: "2024-01-02"})
	if len(events.Events) != 2 || events.Events[1].ID != wakeEvent.ID {
		t.Fatalf("record count, order, or local date filter: %+v", events)
	}
	callTestMCP[mcpEvent](t, session, "add_event", addEventInput{
		RequestID: "bottle", ItemID: &sam.ID, Kind: "Feeding", Reading: "Bottle · 90 mL", OccurredAt: "2024-01-02T00:07:00-05:00",
	})
	care := callTestMCP[careSummaryResult](t, session, "get_care_summary", careSummaryInput{
		ChildID: sam.ID, From: "2024-01-02T00:00:00-05:00", Until: "2024-01-02T06:00:00-05:00",
	})
	if care.SleepState == nil || care.SleepState.State != "asleep" || len(care.Stretches) != 2 ||
		care.Stretches[0].State != "awake" || care.Stretches[0].DurationSeconds != 1080 ||
		care.Stretches[1].State != "asleep" || care.Stretches[1].DurationSeconds != 900 ||
		care.LastFeed == nil || care.LastFeed.Reading != "Bottle · 90 mL" {
		t.Fatalf("overnight care summary: %+v", care)
	}
	page := httptest.NewRecorder()
	newApp(db, location).routes().ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/quick-add?date=2024-01-02", nil))
	if body := page.Body.String(); page.Code != http.StatusOK || !strings.Contains(body, "Awake · 18 min") ||
		strings.Count(body, `aria-label="Edit event: Woke up at`) != 1 {
		t.Fatalf("MCP entries didn't appear correctly on Children: %s", body)
	}

	if err := db.setArchived(t.Context(), furnace.ID, true); err != nil {
		t.Fatal(err)
	}
	archivedWrite, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "add_event", Arguments: addEventInput{RequestID: "archived", ItemID: &furnace.ID, Kind: "Inspection"},
	})
	if err != nil || !archivedWrite.IsError {
		t.Fatalf("unexpected archived item write result: %+v, %v", archivedWrite, err)
	}
	readonly, err := connect(path, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer readonly.Close()
	reader := connectTestMCP(t, newMCPServer(&store{readonly}, location, false))
	list, err := reader.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"get_care_summary", "search_items", "search_timeline"}) {
		t.Fatalf("read-only tools: %v", names)
	}
	denied, err := reader.CallTool(t.Context(), &mcp.CallToolParams{Name: "add_event", Arguments: wake})
	if err == nil && !denied.IsError {
		t.Fatalf("read-only client called a write tool: %+v", denied)
	}
	active := callTestMCP[itemSearchResult](t, reader, "search_items", itemSearchInput{Kind: "HVAC"})
	archived := callTestMCP[itemSearchResult](t, reader, "search_items", itemSearchInput{Kind: "HVAC", IncludeArchived: true})
	if len(active.Items) != 0 || len(archived.Items) != 1 || !archived.Items[0].Archived {
		t.Fatalf("archive filtering: %+v, %+v", active, archived)
	}
}

func TestMCPConcurrentEventRetry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hjem.db")
	db, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	second, err := connect(path, "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	var household int64
	input := addEventInput{RequestID: "retry", ItemID: &household, Kind: "Power outage"}
	type result struct {
		event mcpEvent
		err   error
	}
	results := make(chan result, 2)
	for _, connection := range []*store{db, &store{second}} {
		tools := mcpTools{db: connection, location: time.UTC}
		go func() {
			saved, err := tools.addEvent(t.Context(), input)
			results <- result{saved, err}
		}()
	}
	first, retry := <-results, <-results
	if first.err != nil || retry.err != nil || first.event.ID == 0 || first.event != retry.event {
		t.Fatalf("concurrent retry: %+v, %+v", first, retry)
	}
	values, _, err := db.events(t.Context(), eventFilter{Page: 1})
	if err != nil || len(values) != 1 || values[0].ItemID.Valid {
		t.Fatalf("household event count or target: %+v, %v", values, err)
	}
}

func TestMCPWriteParity(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "hjem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	session := connectTestMCP(t, newMCPServer(db, location, true))
	sam := callTestMCP[mcpItem](t, session, "add_item", addItemInput{RequestID: "child", Name: "Sam", Kind: "child"})
	pet := callTestMCP[mcpItem](t, session, "add_item", addItemInput{RequestID: "pet", Name: "Rex", Kind: "Pet"})
	feed := callTestMCP[mcpEvent](t, session, "add_event", addEventInput{
		RequestID: "feed", ItemID: &sam.ID, Kind: "Feeding", Title: "Bottle", Reading: "Bottle · 90 mL",
	})
	diaper := callTestMCP[mcpEvent](t, session, "add_event", addEventInput{
		RequestID: "diaper", ItemID: &sam.ID, Kind: "Wet + dirty diaper",
	})
	if feed.ID == 0 || diaper.ID == 0 {
		t.Fatal("expected seeded events")
	}

	updated := callTestMCP[mcpEvent](t, session, "update_event", updateEventInput{
		RequestID: "fix-feed", EventID: feed.ID, Kind: "Feeding", Title: "Bottle", Reading: "Bottle · 120 mL",
	})
	if updated.ID != feed.ID || updated.Kind != "Feeding" || updated.Reading != "Bottle · 120 mL" || updated.Title != "Bottle" {
		t.Fatalf("update_event result: %+v", updated)
	}
	retry := callTestMCP[mcpEvent](t, session, "update_event", updateEventInput{
		RequestID: "fix-feed", EventID: feed.ID, Kind: "Feeding", Title: "Bottle", Reading: "Bottle · 120 mL",
	})
	if retry != updated {
		t.Fatalf("update retry: %+v, %+v", retry, updated)
	}
	conflict, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "update_event", Arguments: updateEventInput{RequestID: "fix-feed", EventID: feed.ID, Title: "Different"},
	})
	if err == nil && !conflict.IsError {
		t.Fatalf("update fingerprint conflict: %+v, %v", conflict, err)
	}
	missing, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "update_event", Arguments: updateEventInput{RequestID: "missing-event", EventID: 999999, Title: "x"},
	})
	if err == nil && !missing.IsError {
		t.Fatalf("update of missing event: %+v, %v", missing, err)
	}

	renamed := callTestMCP[mcpItem](t, session, "update_item", updateItemInput{
		RequestID: "rename", ItemID: pet.ID, Name: "Rex Jr.", Kind: "Pet",
	})
	if renamed.ID != pet.ID || renamed.Name != "Rex Jr." || renamed.Kind != "Pet" {
		t.Fatalf("update_item result: %+v", renamed)
	}

	deleted := callTestMCP[mcpDeleted](t, session, "delete_event", deleteEventInput{RequestID: "drop-feed", EventID: feed.ID})
	if deleted.ID != feed.ID || deleted.Deleted != "event" {
		t.Fatalf("delete_event result: %+v", deleted)
	}
	again := callTestMCP[mcpDeleted](t, session, "delete_event", deleteEventInput{RequestID: "drop-feed", EventID: feed.ID})
	if again != deleted {
		t.Fatalf("delete retry: %+v, %+v", again, deleted)
	}
	timeline := callTestMCP[timelineSearchResult](t, session, "search_timeline", timelineSearchInput{ItemID: &sam.ID})
	if len(timeline.Events) != 1 || timeline.Events[0].ID != diaper.ID {
		t.Fatalf("deleted event still listed: %+v", timeline)
	}

	blocked, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "delete_item", Arguments: deleteItemInput{RequestID: "drop-sam", ItemID: sam.ID},
	})
	if err == nil && !blocked.IsError {
		t.Fatalf("delete of item with events: %+v, %v", blocked, err)
	}
	if got := callTestMCP[mcpDeleted](t, session, "delete_item", deleteItemInput{RequestID: "drop-pet", ItemID: pet.ID}); got.ID != pet.ID || got.Deleted != "item" {
		t.Fatalf("delete_item result: %+v", got)
	}
}
