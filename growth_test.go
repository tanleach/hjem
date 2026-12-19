package main

import (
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

func TestParseGrowthReading(t *testing.T) {
	for _, tc := range []struct {
		reading     string
		value       float64
		unit        string
	}{
		{"9.2 kg", 9.2, "kg"},
		{"54,5 cm", 54.5, "cm"},
		{"12 LB", 12, "lb"},
		{"21 in", 21, "in"},
	} {
		value, unit, ok := parseGrowthReading(tc.reading)
		if !ok || value != tc.value || unit != tc.unit {
			t.Fatalf("parseGrowthReading(%q) = %v, %q, %v", tc.reading, value, unit, ok)
		}
	}
	for _, reading := range []string{"", "9.2", "kg", "0 kg", "-3 kg", "9.2 oz", "9.2 kg extra", "abc kg", "1.2.3 kg"} {
		if _, _, ok := parseGrowthReading(reading); ok {
			t.Fatalf("parseGrowthReading(%q) was accepted", reading)
		}
	}
}

func TestBuildGrowthSeries(t *testing.T) {
	if series := buildGrowthSeries(nil, "Weight"); series != nil {
		t.Fatalf("empty series: %+v", series)
	}
	single := buildGrowthSeries([]growthPoint{{At: 100, Value: 3.2, Unit: "kg"}}, "Weight")
	if single == nil || single.Previous != nil || single.Latest.Change != "" || single.Count != 1 ||
		!strings.Contains(string(single.Chart), "<circle") || strings.Contains(string(single.Chart), "<polyline") {
		t.Fatalf("single-point series: %+v", single)
	}
	series := buildGrowthSeries([]growthPoint{
		{At: 100, Value: 3.2, Unit: "kg"},
		{At: 200, Value: 3.5, Unit: "kg"},
		{At: 300, Value: 3.4, Unit: "kg"},
	}, "Weight")
	if series.Latest.Change != "-0.1 kg" || series.Previous == nil || series.Previous.Value != 3.5 || series.Count != 3 {
		t.Fatalf("series delta: %+v, %+v", series.Latest, series.Previous)
	}
	mixed := buildGrowthSeries([]growthPoint{
		{At: 100, Value: 54, Unit: "cm"},
		{At: 200, Value: 21.3, Unit: "in"},
	}, "Height")
	if mixed.Latest.Change != "" || mixed.Previous == nil {
		t.Fatalf("mixed-unit delta: %+v", mixed.Latest)
	}
	if got := growthDelta(-0.35, "kg"); got != "-0.35 kg" {
		t.Fatalf("growthDelta: %q", got)
	}
}

func TestGrowthMeasurementsOnCarePage(t *testing.T) {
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
		when, kind    string
		reading       string
	}{
		{url.Values{"measurement": {"weight"}, "weight_value": {"3,2"}, "weight_unit": {"kg"}}, "07:00", "Weight", "3.2 kg"},
		{url.Values{"measurement": {"weight"}, "weight_value": {"3.5"}, "weight_unit": {"kg"}}, "07:30", "Weight", "3.5 kg"},
		{url.Values{"measurement": {"height"}, "height_value": {"54"}, "height_unit": {"cm"}}, "08:00", "Height", "54 cm"},
	} {
		saved := post(tc.fields, tc.when)
		if saved.Code != http.StatusSeeOther {
			t.Fatalf("%s measurement was not saved: %s", tc.when, saved.Body)
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(saved.Header().Get("Location"), "/quick-add?saved="), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		value, err := db.getEvent(t.Context(), id)
		if err != nil || value.Kind != tc.kind || value.Reading != tc.reading {
			t.Fatalf("unexpected saved measurement at %s: %+v, %v", tc.when, value, err)
		}
	}
	invalid := post(url.Values{"measurement": {"weight"}, "weight_value": {"-1"}, "weight_unit": {"kg"}}, "09:00")
	if body := invalid.Body.String(); invalid.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "Enter a positive weight value.") {
		t.Fatalf("expected weight value feedback: %s", body)
	}
	wrongUnit := post(url.Values{"measurement": {"weight"}, "weight_value": {"3"}, "weight_unit": {"cm"}}, "09:30")
	if body := wrongUnit.Body.String(); wrongUnit.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "Choose kg or lb for the weight unit.") {
		t.Fatalf("expected weight unit feedback: %s", body)
	}

	review := httptest.NewRecorder()
	handler.ServeHTTP(review, httptest.NewRequest(http.MethodGet, "/quick-add?date=2024-02-02", nil))
	body := review.Body.String()
	if review.Code != http.StatusOK || !strings.Contains(body, `id="growth-heading"`) ||
		!strings.Contains(body, "3.5 kg") || !strings.Contains(body, "0.3 kg since") ||
		!strings.Contains(body, "54 cm") || !strings.Contains(body, "growth-chart") ||
		!strings.Contains(body, "2 measurements") || !strings.Contains(body, "1 measurement<") {
		t.Fatalf("expected growth panel with latest values and delta: %s", body)
	}
	_, timeline, found := strings.Cut(body, `id="care-timeline-heading"`)
	if !found || !strings.Contains(timeline, "Weight") || !strings.Contains(timeline, "3.5 kg") ||
		!strings.Contains(timeline, "Height") || !strings.Contains(timeline, "54 cm") {
		t.Fatalf("expected measurements in the day timeline: %s", body)
	}

	from := time.Date(2024, 2, 2, 0, 0, 0, 0, time.UTC).Unix()
	history, err := db.careEventsForDay(t.Context(), from, from+24*3600)
	if err != nil {
		t.Fatal(err)
	}
	kinds := make([]string, 0, len(history[child]))
	for _, value := range history[child] {
		kinds = append(kinds, value.Kind)
	}
	if len(kinds) != 3 || kinds[0] != "Height" || kinds[1] != "Weight" || kinds[2] != "Weight" {
		t.Fatalf("day care events: %v", kinds)
	}
	summaries, err := db.careSummaries(t.Context(), from, from+24*3600)
	if err != nil {
		t.Fatal(err)
	}
	if summary := summaries[child]; summary.Sleep != nil || summary.Feeding != nil || summary.Diaper != nil {
		t.Fatalf("measurements leaked into care summary: %+v", summary)
	}
}

func TestCareSummaryIncludesMeasurements(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "hjem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	child, err := db.saveItem(t.Context(), item{Name: "Sam", Kind: "Child"})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour).Unix()
	for _, tc := range []struct {
		kind, reading string
		at            int64
	}{
		{"Weight", "3.2 kg", base - 3600},
		{"Weight", "3.5 kg", base},
		{"Height", "54 cm", base},
	} {
		if _, err := db.saveEvent(t.Context(), event{
			ItemID: sql.NullInt64{Int64: child, Valid: true}, Kind: tc.kind, OccurredAt: tc.at, Reading: tc.reading,
		}, false); err != nil {
			t.Fatal(err)
		}
	}
	tools := mcpTools{db: db, location: time.UTC}
	summary, err := tools.getCare(t.Context(), careSummaryInput{ChildID: child})
	if err != nil {
		t.Fatal(err)
	}
	if len(summary.Measurements) != 2 {
		t.Fatalf("measurements: %+v", summary.Measurements)
	}
	if summary.Measurements[0].Kind != "Height" || summary.Measurements[0].Reading != "54 cm" {
		t.Fatalf("height measurement: %+v", summary.Measurements[0])
	}
	if summary.Measurements[1].Kind != "Weight" || summary.Measurements[1].Reading != "3.5 kg" {
		t.Fatalf("weight measurement: %+v", summary.Measurements[1])
	}
}