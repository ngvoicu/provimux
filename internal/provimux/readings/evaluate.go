package readings

import "slices"

// Evaluate projects a reading under the observed facts. Its returned references
// share the reading's immutable data.
func Evaluate(r *Reading, f Facts, generatedAt Instant, client string, unknownRewrite bool) Result {
	if r == nil {
		return Result{}
	}
	f = f.normalized()
	result := Result{
		Billing: Select(r.Price.Billing, f), Access: r.Access, RecommendedAPI: r.RecommendedAPI(),
		Reference: r.Price.Reference, Limits: r.Limits.Values(), Registration: r.registration(f.API),
		OutputKinds: r.Modalities.Output, Conditions: r.Price.Conditions, Promotional: r.Price.Promotional,
	}
	if result.Conditions == nil {
		result.Conditions = []string{}
	}
	if !unknownRewrite {
		result.ProfileID = Select(r.Cache.Regimes, f)
	}
	writeKey := "*"
	if result.ProfileID != nil {
		writeKey = *result.ProfileID
		profile := r.Cache.Profiles[writeKey]
		result.RetentionS, result.RelyOnS = profile.RetentionS, profile.RelyOnS
		if through, ok := profile.Through[client]; client != "" && ok {
			result.RelyOnS = &through.RelyOnS
		}
	}
	if !f.coveredBy(generatedAt) {
		return result
	}
	meters := [4]func(*Card) *float64{
		func(card *Card) *float64 { return card.Input },
		func(card *Card) *float64 { return card.Output },
		func(card *Card) *float64 { return card.CacheRead },
		func(card *Card) *float64 {
			if rate, ok := card.CacheWrite[writeKey]; ok {
				return rate
			}
			return card.CacheWrite["*"]
		},
	}
	for i, meter := range meters {
		if i == 3 && unknownRewrite {
			break
		}
		result.Price[i] = selectRows(r.Price.Text, f, func(card *Card) *float64 {
			if card == nil {
				return nil
			}
			return meter(card)
		})
	}
	return result
}

// registration is what a client registers the model with for a request on api: the effort default and whether
// effort can change mid-conversation only for an API the reading names.
func (r *Reading) registration(api *string) Registration {
	result := Registration{InputKinds: r.Modalities.Input, EffortLevels: r.EffortLevels}
	if api != nil && slices.Contains(r.APIs, *api) {
		result.EffortDefault = r.EffortDefault
		result.EffortUpdates = new(false)
		if update, stated := r.EffortUpdates[*api]; stated {
			result.EffortUpdates = update
		}
	}
	return result
}
