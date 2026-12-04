package savings

import (
	"math"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// A native value keeps its published currency, unit and scale. Quantities are
// comparable only when they were reported in the meter's own unit.
type nativeValue struct {
	Meter    string   `json:"meter"`
	Currency *string  `json:"currency"`
	Unit     *string  `json:"unit"`
	Per      *float64 `json:"per"`
	Quantity float64  `json:"quantity"`
	Rate     *float64 `json:"rate"`
	Amount   *float64 `json:"amount"`
}

func selectNative(rates readings.Rates, facts readings.Facts, generated readings.Instant, detail usage.Detail) []nativeValue {
	var values []nativeValue
	for _, meter := range rates.Other {
		if meter.Unit == nil {
			continue
		}
		count := nativeCount(detail, meter.Meter, *meter.Unit)
		if count == nil || *count < 0 || !finite(*count) {
			continue
		}
		value := nativeValue{Meter: meter.Meter, Currency: meter.Currency, Unit: meter.Unit, Per: meter.Per, Quantity: *count,
			Rate: readings.SelectPrice(meter.Rates, facts, generated)}
		if *count == 0 {
			value.Amount = new(float64)
		} else if value.Rate != nil && value.Per != nil && *value.Per > 0 && value.Currency != nil {
			if amount := *count * *value.Rate / *value.Per; finite(amount) {
				value.Amount = &amount
			}
		}
		values = append(values, value)
	}
	return values
}

func finite(value float64) bool { return !math.IsNaN(value) && !math.IsInf(value, 0) }

func nativeCount(d usage.Detail, meter, unit string) *float64 {
	var count *int64
	switch meter + "/" + unit {
	case "web_search/search":
		count = d.WebSearchRequests
	case "image.output/image":
		count = d.ImageCount
	case "image.input/token":
		count = d.ImageInputTokens
	case "image.output/token":
		count = d.ImageOutputTokens
	case "image.cache_read/token":
		count = d.CachedImageTokens
	case "audio.input/token":
		count = d.AudioInputTokens
	case "audio.output/token":
		count = d.AudioOutputTokens
	case "audio.cache_read/token":
		count = d.CachedAudioTokens
	case "video.input/token":
		count = d.VideoInputTokens
	}
	if count != nil {
		return new(float64(*count))
	}
	return nil
}

// Text charges require a proven text partition. Explicit modality counters
// that include other media prevent valuing the same tokens again as text.
func hasNonTextTokens(d usage.Detail) bool {
	return deref(d.ImageInputTokens) > 0 || deref(d.AudioInputTokens) > 0 || deref(d.VideoInputTokens) > 0 ||
		deref(d.FileInputTokens) > 0 || deref(d.ImageOutputTokens) > 0 || deref(d.AudioOutputTokens) > 0 ||
		deref(d.CachedImageTokens) > 0 || deref(d.CachedAudioTokens) > 0
}
