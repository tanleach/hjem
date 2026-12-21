package main

import (
	"context"
	"fmt"
	"html/template"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// growthCareKinds lists the measurement event kinds charted on the Children page.
const growthCareKinds = `'weight', 'height'`
const growthChartLimit = 60

var measurementUnits = map[string][]string{
	"weight": {"lb", "oz", "kg"},
	"height": {"ft", "in", "cm"},
}

var growthReadingRE = regexp.MustCompile(`(?i)^([0-9]+(?:[.,][0-9]+)?)\s*(kg|lb|oz|cm|in|ft)(?:\s+([0-9]+(?:[.,][0-9]+)?)\s*(oz|in))?$`)

// Multipliers normalize weight to ounces and height to inches for comparisons.
var growthFactors = map[string]float64{
	"kg": 16 / 0.45359237, "lb": 16, "oz": 1,
	"cm": 1 / 2.54, "ft": 12, "in": 1,
}

type growthPoint struct {
	At      int64
	Value   float64
	Unit    string
	Reading string
	Change  string
}

type growthSeries struct {
	Latest   growthPoint
	Previous *growthPoint
	Chart    template.HTML
	Count    int
}

type growthSummary struct {
	Weight, Height *growthSeries
}

type growthHistory struct {
	recent []growthPoint
	count  int
}

func (h *growthHistory) add(point growthPoint) {
	if len(h.recent) < growthChartLimit {
		h.recent = append(h.recent, point)
	} else {
		h.recent[h.count%growthChartLimit] = point
	}
	h.count++
}

func (h *growthHistory) series(label string) *growthSeries {
	latest := h.recent
	if h.count > growthChartLimit {
		// The next slot to overwrite is the oldest retained point.
		start := h.count % growthChartLimit
		latest = append(slices.Clone(latest[start:]), latest[:start]...)
	}
	series := buildGrowthSeries(latest, label)
	series.Count = h.count
	return series
}

// parseGrowthReading returns compound readings in their smaller unit.
func parseGrowthReading(reading string) (float64, string, bool) {
	match := growthReadingRE.FindStringSubmatch(strings.TrimSpace(reading))
	if match == nil {
		return 0, "", false
	}
	value, err := strconv.ParseFloat(strings.ReplaceAll(match[1], ",", "."), 64)
	unit := strings.ToLower(match[2])
	if err != nil {
		return 0, "", false
	}
	if match[3] != "" {
		extra, err := strconv.ParseFloat(strings.ReplaceAll(match[3], ",", "."), 64)
		minor := strings.ToLower(match[4])
		if err != nil || (unit == "lb" && minor != "oz") || (unit == "ft" && minor != "in") ||
			(unit != "lb" && unit != "ft") || extra >= growthFactors[unit] || math.Trunc(value) != value {
			return 0, "", false
		}
		value, unit = value*growthFactors[unit]+extra, minor
	}
	return value, unit, value > 0 && !math.IsInf(value*growthFactors[unit], 0)
}

func (db *store) growthForChild(ctx context.Context, now int64) (map[int64]growthSummary, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT e.item_id, lower(e.kind), e.occurred_at, e.reading
		FROM events e JOIN items i ON i.id = e.item_id
		WHERE i.archived = 0 AND i.kind = ? COLLATE NOCASE AND e.occurred_at <= ?
			AND lower(e.kind) IN (`+growthCareKinds+`)
		ORDER BY e.item_id, e.occurred_at, e.id`, childItemKind, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type key struct {
		id   int64
		kind string
	}
	histories := make(map[key]*growthHistory)
	for rows.Next() {
		var (
			entry   key
			at      int64
			reading string
		)
		if err := rows.Scan(&entry.id, &entry.kind, &at, &reading); err != nil {
			return nil, err
		}
		if value, unit, ok := parseGrowthReading(reading); ok && slices.Contains(measurementUnits[entry.kind], unit) {
			history := histories[entry]
			if history == nil {
				history = &growthHistory{}
				histories[entry] = history
			}
			history.add(growthPoint{At: at, Value: value, Unit: unit, Reading: reading})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	summaries := make(map[int64]growthSummary)
	for entry, history := range histories {
		summary := summaries[entry.id]
		switch entry.kind {
		case "weight":
			summary.Weight = history.series("Weight")
		case "height":
			summary.Height = history.series("Height")
		}
		summaries[entry.id] = summary
	}
	return summaries, nil
}

// buildGrowthSeries expects points oldest first and charts the newest 60.
func buildGrowthSeries(values []growthPoint, label string) *growthSeries {
	if len(values) == 0 {
		return nil
	}
	series := &growthSeries{Latest: values[len(values)-1], Count: len(values)}
	if len(values) > growthChartLimit {
		values = values[len(values)-growthChartLimit:]
	}
	series.Chart = growthChartSVG(values, label)
	if len(values) >= 2 {
		previous := values[len(values)-2]
		series.Previous = &previous
		unit := series.Latest.Unit
		series.Latest.Change = growthDelta(series.Latest.Value-previous.Value*(growthFactors[previous.Unit]/growthFactors[unit]), unit)
	}
	return series
}

func growthDelta(delta float64, unit string) string {
	delta = math.Round(delta*100) / 100
	sign := "+"
	if delta < 0 {
		sign = "-"
	}
	return sign + strconv.FormatFloat(math.Abs(delta), 'f', -1, 64) + " " + unit
}

func growthChartSVG(values []growthPoint, label string) template.HTML {
	const width, height, pad = 320.0, 72.0, 10.0
	normalized := make([]float64, len(values))
	for i, point := range values {
		normalized[i] = point.Value * growthFactors[point.Unit]
	}
	minValue, maxValue := slices.Min(normalized), slices.Max(normalized)
	xs, ys := make([]float64, len(values)), make([]float64, len(values))
	for i, value := range normalized {
		xs[i] = pad + (width-2*pad)*float64(i)/float64(max(len(values)-1, 1))
		ys[i] = height / 2
		if maxValue-minValue > 1e-6 {
			ys[i] = height - pad - (height-2*pad)*((value-minValue)/(maxValue-minValue))
		}
	}
	if len(values) == 1 {
		xs[0], ys[0] = width/2, height/2
	}
	coords := make([]string, len(values))
	for i := range values {
		coords[i] = fmt.Sprintf("%.1f,%.1f", xs[i], ys[i])
	}
	var chart strings.Builder
	fmt.Fprintf(&chart, `<svg class="growth-chart" viewBox="0 0 320 72" role="img" aria-label="%s trend across %d measurements">`, label, len(values))
	if len(values) > 1 {
		fmt.Fprintf(&chart, `<polyline points="%s" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/>`, strings.Join(coords, " "))
	}
	fmt.Fprintf(&chart, `<circle cx="%.1f" cy="%.1f" r="3.5" fill="currentColor"/></svg>`, xs[len(xs)-1], ys[len(ys)-1])
	return template.HTML(chart.String())
}

// latestCareMeasurements returns the newest Weight and Height events for one child.
func (db *store) latestCareMeasurements(ctx context.Context, childID, now int64) ([]careActivity, error) {
	rows, err := db.QueryContext(ctx, `
		WITH ranked AS (
			SELECT kind, occurred_at, reading,
				ROW_NUMBER() OVER (PARTITION BY lower(kind) ORDER BY occurred_at DESC, id DESC) AS position
			FROM events WHERE item_id = ? AND occurred_at <= ? AND lower(kind) IN (`+growthCareKinds+`)
		)
		SELECT kind, occurred_at, reading FROM ranked WHERE position = 1 ORDER BY lower(kind)`, childID, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var measurements []careActivity
	for rows.Next() {
		var value careActivity
		if err := rows.Scan(&value.Kind, &value.OccurredAt, &value.Reading); err != nil {
			return nil, err
		}
		measurements = append(measurements, value)
	}
	return measurements, rows.Err()
}
