// Package main provides podcast statistics analysis and TUI.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
)

var (
	ErrUnableToParseAsFeed = errors.New("unable to parse as RSS or Atom feed")
	ErrNoEpisodesFound     = errors.New("no episodes found")
	ErrInvalidNumber       = errors.New("please enter a valid number")
	ErrInvalidPositiveNum  = errors.New("please enter a positive number")
)

// Default playback speed used when no cached or backup value is available.
const defaultSpeed = 2.0

// Reusable prompt helpers to reduce duplication in CLI mode.
func promptConfirm(title, affirmative, negative string, dest *bool) error {
	return huh.NewConfirm().
		Title(title).
		Affirmative(affirmative).
		Negative(negative).
		Value(dest).
		Run()
}

func promptInt(title string, dest *string) error {
	return huh.NewInput().
		Title(title).
		Value(dest).
		Validate(func(s string) error {
			if _, err := strconv.Atoi(s); err != nil {
				return ErrInvalidNumber
			}

			return nil
		}).
		Run()
}

func promptSpeed(def float64, dest *string) error {
	return huh.NewInput().
		Title(fmt.Sprintf("What playback speed do you use? (default %.1f)", def)).
		Placeholder(fmt.Sprintf("%.1f", def)).
		Value(dest).
		Validate(func(s string) error {
			if s == "" {
				return nil
			}

			speed, err := strconv.ParseFloat(s, 64)
			if err != nil || speed <= 0 {
				return ErrInvalidPositiveNum
			}

			return nil
		}).
		Run()
}

// Helper to compute unlistened count with optional cached flow.
func resolveUnlistenedCount(cache *CacheData, url string, useCached bool, defaultCount int) int {
	cachedCount, found := getCachedUnlistenedCount(cache, url)
	if !found {
		var input string
		if err := promptInt(fmt.Sprintf("How many episodes are unlistened? (default %d)", defaultCount), &input); err == nil && input != "" {
			val, _ := strconv.Atoi(input)

			return val
		}

		return defaultCount
	}

	fmt.Printf("  Cached unlistened episodes: %d\n", cachedCount)

	if useCached {
		fmt.Printf("  Using cached unlistened count (--cached=unlistened or --cached=all)\n")

		return cachedCount
	}

	var useCachedAns bool
	if err := promptConfirm(
		fmt.Sprintf("Use cached unlistened count of %d?", cachedCount),
		"Yes",
		"No, enter new value",
		&useCachedAns,
	); err != nil {
		fmt.Printf("  Error reading input, using cached value (%d)\n", cachedCount)

		return cachedCount
	}

	if useCachedAns {
		return cachedCount
	}

	var input string
	if err := promptInt("How many episodes are unlistened?", &input); err != nil {
		fmt.Printf("  Error reading input, using cached value (%d)\n", cachedCount)

		return cachedCount
	}

	if input == "" {
		return defaultCount
	}

	val, _ := strconv.Atoi(input)

	return val
}

func resolvePlaybackSpeedWithCache(cachedSpeed float64, hasCache bool, useCached bool) float64 {
	if !hasCache {
		var input string
		if err := promptSpeed(defaultSpeed, &input); err != nil {
			fmt.Printf("  Error reading input, using default (%.1fx)\n", defaultSpeed)

			return defaultSpeed
		}

		if input == "" {
			fmt.Printf("  Using default playback speed (%.1fx)\n", defaultSpeed)

			return defaultSpeed
		}

		val, _ := strconv.ParseFloat(input, 64)

		return val
	}

	fmt.Printf("  Cached playback speed: %.1fx\n", cachedSpeed)

	if useCached {
		fmt.Printf("  Using cached playback speed (--cached=speed or --cached=all)\n")

		return cachedSpeed
	}

	var useCachedAns bool
	if err := promptConfirm(
		fmt.Sprintf("Use cached playback speed of %.1fx?", cachedSpeed),
		"Yes",
		"No, enter new speed",
		&useCachedAns,
	); err != nil {
		fmt.Printf("  Error reading input, using cached speed (%.1fx)\n", cachedSpeed)

		return cachedSpeed
	}

	if useCachedAns {
		return cachedSpeed
	}

	var input string
	if err := promptSpeed(defaultSpeed, &input); err != nil {
		fmt.Printf("  Error reading input, using default (%.1fx)\n", defaultSpeed)

		return defaultSpeed
	}

	if input == "" {
		fmt.Printf("  Using default playback speed (%.1fx)\n", defaultSpeed)

		return defaultSpeed
	}

	val, _ := strconv.ParseFloat(input, 64)

	return val
}

// TUI-compatible version: non-interactive; uses cache/defaults only.
func analyzePodcastTUI( //nolint:funlen
	podcast Outline,
	cache *CacheData,
	useCachedUnlistened, useCachedSpeed bool,
	speedSettings map[string]float64,
	defSpeed float64,
) (PodcastStats, error) {
	stats := PodcastStats{Title: podcast.Title, SortTitle: podcast.SortTitle, URL: podcast.XMLURL}
	if stats.Title == "" {
		stats.Title = podcast.Text
	}

	stats.Title = strings.ReplaceAll(stats.Title, "&amp;", "&") // Clean up title

	// Fetch the RSS/Atom feed with proper user agent
	client := &http.Client{}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, podcast.XMLURL, nil)
	if err != nil {
		return stats, err
	}

	// Set a browser-like user agent to avoid being blocked
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/91.0.4472.124 Safari/537.36")

	resp, err := client.Do(req)
	if err != nil {
		return stats, err
	}

	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return stats, err
	}

	// Try to parse as RSS first, then Atom
	var (
		items    []Item
		dates    []time.Time
		hasValue bool
	)
	if rss, err := parseRSS(data); err == nil {
		items = rss.Channel.Items
		dates = extractDatesFromRSS(items)
		hasValue = rss.Channel.Value != nil
	} else if atom, err := parseAtom(data); err == nil {
		dates = extractDatesFromAtom(atom.Entries)
	} else {
		return stats, ErrUnableToParseAsFeed
	}

	if len(dates) == 0 {
		return stats, ErrNoEpisodesFound
	}

	if hasValue && !strings.HasPrefix(stats.Title, "⚡") {
		stats.Title = "⚡ " + stats.Title
	}

	// Handle unlistened count: respect cache preference from config
	unlistenedCount := len(dates)

	if cachedCount, found := getCachedUnlistenedCount(cache, podcast.XMLURL); found {
		if useCachedUnlistened {
			unlistenedCount = cachedCount
		} else {
			// Use all episodes if user chose not to use cached value
			unlistenedCount = len(dates)
		}
	} else {
		updateCache(cache, podcast.XMLURL, unlistenedCount)
	}

	// Validate input
	if unlistenedCount < 0 {
		unlistenedCount = 0
	} else if unlistenedCount > len(dates) {
		unlistenedCount = len(dates)
	}

	// Handle playback speed: respect cache preference and check speedSettings
	playbackSpeed := defSpeed
	if speed, found := speedSettings[podcast.XMLURL]; found {
		// Use speed from backup database if available
		playbackSpeed = speed
	} else if cachedSpeed, found := getCachedPlaybackSpeed(cache, podcast.XMLURL); found {
		if useCachedSpeed {
			playbackSpeed = cachedSpeed
		}
		// Otherwise use default
	}

	stats.UnlistenedEpisodes = unlistenedCount
	stats.PlaybackSpeed = playbackSpeed
	stats.AvgEpisodeLengthMins = calculateAverageLength(items) / playbackSpeed // Adjust for playback speed
	stats.AvgDaysBetween = calculateAverageDaysBetween(dates)
	stats.DaysSinceLatest = calculateDaysSinceLatest(dates)
	stats.CompositeScore = calculateCompositeScore(stats)

	return stats, nil
}

// CLI version: interactive prompts using huh helpers.
func analyzePodcastCLI( //nolint:funlen
	podcast Outline,
	cache *CacheData,
	useCachedUnlistened, useCachedSpeed bool,
) (PodcastStats, error) {
	stats := PodcastStats{
		Title:     podcast.Title,
		SortTitle: podcast.SortTitle,
		URL:       podcast.XMLURL,
	}

	if stats.Title == "" {
		stats.Title = podcast.Text
	}

	stats.Title = strings.ReplaceAll(stats.Title, "&amp;", "&") // Clean up title

	// Fetch the RSS/Atom feed with proper user agent
	client := &http.Client{}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, podcast.XMLURL, nil)
	if err != nil {
		return stats, err
	}

	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/91.0.4472.124 Safari/537.36")

	resp, err := client.Do(req)
	if err != nil {
		return stats, err
	}

	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return stats, err
	}

	// Try to parse as RSS first, then Atom
	var (
		items    []Item
		dates    []time.Time
		hasValue bool
	)

	if rss, err := parseRSS(data); err == nil {
		items = rss.Channel.Items
		dates = extractDatesFromRSS(items)
		hasValue = rss.Channel.Value != nil
	} else if atom, err := parseAtom(data); err == nil {
		dates = extractDatesFromAtom(atom.Entries)
	} else {
		return stats, ErrUnableToParseAsFeed
	}

	if len(dates) == 0 {
		return stats, ErrNoEpisodesFound
	}

	// Update title with lightning bolt if podcast supports value-for-value
	if hasValue && !strings.HasPrefix(stats.Title, "⚡") {
		stats.Title = "⚡ " + stats.Title
	}

	fmt.Printf("  Total episodes in feed: %d\n", len(dates))

	unlistenedCount := resolveUnlistenedCount(cache, podcast.XMLURL, useCachedUnlistened, len(dates))
	if unlistenedCount < 0 {
		unlistenedCount = 0
	} else if unlistenedCount > len(dates) {
		unlistenedCount = len(dates)
	}

	updateCache(cache, podcast.XMLURL, unlistenedCount)

	cachedSpeed, hasCache := getCachedPlaybackSpeed(cache, podcast.XMLURL)
	playbackSpeed := resolvePlaybackSpeedWithCache(cachedSpeed, hasCache, useCachedSpeed)

	updateCacheWithPlaybackSpeed(cache, podcast.XMLURL, unlistenedCount, playbackSpeed)

	stats.UnlistenedEpisodes = unlistenedCount
	stats.PlaybackSpeed = playbackSpeed
	stats.AvgEpisodeLengthMins = calculateAverageLength(items) / playbackSpeed // Adjust for playback speed
	stats.AvgDaysBetween = calculateAverageDaysBetween(dates)
	stats.DaysSinceLatest = calculateDaysSinceLatest(dates)
	stats.CompositeScore = calculateCompositeScore(stats)

	return stats, nil
}

// HistogramData holds the calculated histogram bucket data.
type HistogramData struct {
	Buckets  []int
	Labels   []string
	MaxCount int
	MinScore float64
	MaxScore float64
}

// calculateHistogramData computes histogram bucket data from podcast statistics.
// Returns bucket counts, labels, max count, and min/max scores for rendering.
//
//nolint:funlen // Complex histogram calculation; splitting would reduce cohesion
func calculateHistogramData(stats []PodcastStats) HistogramData {
	if len(stats) == 0 {
		return HistogramData{}
	}

	// Find min and max scores for dynamic range
	minScore := stats[0].CompositeScore
	maxScore := stats[0].CompositeScore

	for _, stat := range stats {
		if stat.CompositeScore < minScore {
			minScore = stat.CompositeScore
		}

		if stat.CompositeScore > maxScore {
			maxScore = stat.CompositeScore
		}
	}

	// Create 10 buckets with dynamic range
	buckets := make([]int, 10)
	labels := make([]string, 10)

	bucketSize := (maxScore - minScore) / 10.0
	if bucketSize == 0 {
		bucketSize = 1.0 // Prevent division by zero if all scores are the same
	}

	// Calculate the maximum width needed for formatting numbers
	maxWidth := 0

	for i := range 10 {
		low := minScore + float64(i)*bucketSize
		high := minScore + float64(i+1)*bucketSize
		lowStr := fmt.Sprintf("%.1f", low)
		highStr := fmt.Sprintf("%.1f", high)

		if len(lowStr) > maxWidth {
			maxWidth = len(lowStr)
		}

		if len(highStr) > maxWidth {
			maxWidth = len(highStr)
		}
	}

	for i := range 10 {
		low := minScore + float64(i)*bucketSize
		high := minScore + float64(i+1)*bucketSize
		labels[i] = fmt.Sprintf("%*s - %*s", maxWidth, fmt.Sprintf("%.1f", low), maxWidth, fmt.Sprintf("%.1f", high))
	}

	// Distribute scores into buckets
	for _, stat := range stats {
		bucketIndex := int((stat.CompositeScore - minScore) / bucketSize)
		if bucketIndex >= 10 {
			bucketIndex = 9
		}

		if bucketIndex < 0 {
			bucketIndex = 0
		}

		buckets[bucketIndex]++
	}

	// Find max count for scaling
	maxCount := 0
	for _, count := range buckets {
		if count > maxCount {
			maxCount = count
		}
	}

	return HistogramData{
		Buckets:  buckets,
		Labels:   labels,
		MaxCount: maxCount,
		MinScore: minScore,
		MaxScore: maxScore,
	}
}

// rgbToHSL converts RGB [0..255] to HSL [0..1, 0..1, 0..1].
func rgbToHSL(r, g, b int) (float64, float64, float64) {
	redFloat := float64(r) / 255.0
	greenFloat := float64(g) / 255.0
	blueFloat := float64(b) / 255.0

	maxVal := max(redFloat, max(greenFloat, blueFloat))
	minVal := min(redFloat, min(greenFloat, blueFloat))
	lightness := (maxVal + minVal) / 2.0

	var hue, saturation float64
	if maxVal == minVal {
		hue, saturation = 0, 0 // achromatic
	} else {
		delta := maxVal - minVal
		if lightness > 0.5 {
			saturation = delta / (2.0 - maxVal - minVal)
		} else {
			saturation = delta / (maxVal + minVal)
		}

		switch maxVal {
		case redFloat:
			hue = (greenFloat - blueFloat) / delta
			if greenFloat < blueFloat {
				hue += 6.0
			}
		case greenFloat:
			hue = (blueFloat-redFloat)/delta + 2.0
		case blueFloat:
			hue = (redFloat-greenFloat)/delta + 4.0
		}

		hue /= 6.0
	}

	return hue, saturation, lightness
}

// hslToRGB converts HSL [0..1, 0..1, 0..1] to RGB [0..255].
func hslToRGB(hue, saturation, lightness float64) (int, int, int) {
	hueToRGB := func(pVal, qVal, tVal float64) float64 {
		if tVal < 0 {
			tVal++
		}

		if tVal > 1 {
			tVal--
		}

		if tVal < 1.0/6.0 {
			return pVal + (qVal-pVal)*6.0*tVal
		}

		if tVal < 1.0/2.0 {
			return qVal
		}

		if tVal < 2.0/3.0 {
			return pVal + (qVal-pVal)*(2.0/3.0-tVal)*6.0
		}

		return pVal
	}

	var redFloat, greenFloat, blueFloat float64
	if saturation == 0 {
		redFloat, greenFloat, blueFloat = lightness, lightness, lightness // achromatic
	} else {
		var qVal float64
		if lightness < 0.5 {
			qVal = lightness * (1 + saturation)
		} else {
			qVal = lightness + saturation - lightness*saturation
		}

		pVal := 2*lightness - qVal
		redFloat = hueToRGB(pVal, qVal, hue+1.0/3.0)
		greenFloat = hueToRGB(pVal, qVal, hue)
		blueFloat = hueToRGB(pVal, qVal, hue-1.0/3.0)
	}

	return int(redFloat*255 + 0.5), int(greenFloat*255 + 0.5), int(blueFloat*255 + 0.5)
}

// gradientColors produces an HSL-interpolated gradient between two hex color strings.
// Interpolates hue, saturation, and lightness independently for smoother perceptual transitions.
// Returns at least 1 color (start) if bucketCount < 2.
func gradientColors(startHex, endHex string, bucketCount int) []string {
	if bucketCount <= 1 {
		return []string{startHex}
	}

	// Convert hex strings to color.Color and extract RGB components
	extractRGB := func(hexStr string) (int, int, int) {
		col := lipgloss.Color(hexStr)
		r, g, b, _ := col.RGBA()
		// RGBA() returns uint32 values in range [0, 0xffff], so we need to scale down to [0, 255]
		return int(r >> 8), int(g >> 8), int(b >> 8)
	}

	startR, startG, startB := extractRGB(startHex)
	endR, endG, endB := extractRGB(endHex)

	// Convert to HSL
	startH, startS, startL := rgbToHSL(startR, startG, startB)
	endH, endS, endL := rgbToHSL(endR, endG, endB)

	// Interpolate in HSL space
	colors := make([]string, bucketCount)
	for i := range bucketCount {
		t := float64(i) / float64(bucketCount-1)
		h := startH + (endH-startH)*t
		s := startS + (endS-startS)*t
		l := startL + (endL-startL)*t

		r, g, b := hslToRGB(h, s, l)
		colors[i] = fmt.Sprintf("#%02X%02X%02X", r, g, b)
	}

	return colors
}

// Global bucketColors: HSL-interpolated gradient from red (intimidating) to green (manageable).
var bucketColors = gradientColors("#FF0000", "#00FF00", 10) //nolint:gochecknoglobals // Styling constants

// renderHistogramBars generates the histogram bar visualization as a string.
// Takes histogram data, terminal width, and podcast count to produce formatted output.
func renderHistogramBars(histData HistogramData, terminalWidth, podcastCount int) string {
	var s strings.Builder

	s.WriteString(fmt.Sprintf("Composite Score Distribution (%d podcasts):\n\n", podcastCount))

	barWidth := 50
	if terminalWidth > 0 && terminalWidth < 80 {
		barWidth = terminalWidth - 30 // Adjust for smaller terminals
	}

	for i, count := range histData.Buckets {
		label := histData.Labels[i]
		bucketNumber := 10 - i // Reverse numbering for priority semantics

		barLength := 0
		if histData.MaxCount > 0 {
			barLength = (count * barWidth) / histData.MaxCount
		}

		bar := strings.Repeat("█", barLength)
		barStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(bucketColors[bucketNumber-1]))

		s.WriteString(fmt.Sprintf("%2d: %s |%s %d\n", bucketNumber, label, barStyle.Render(bar), count))
	}

	s.WriteString("\n📈 Legend:\n")
	s.WriteString("• Higher scores = More episodes/longer/less frequent/older\n")
	s.WriteString("• Score = Unlistened Episodes × Avg Length (mins) + Avg Days Between + Days Since Latest\n")
	s.WriteString("• Colors: ")
	s.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(bucketColors[len(bucketColors)-1])).Render("Green (manageable)"))
	s.WriteString(" > ")
	s.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(bucketColors[0])).Render("Red (intimidating)"))

	return s.String()
}
