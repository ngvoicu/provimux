package readings

// Evaluate projects a reading under the observed facts. Its returned references
// share the reading's immutable data.
func Evaluate(r *Reading, f Facts, generatedAt Instant, client string, unknownRewrite bool) Result {
	if r == nil {
		return Result{}
	}
	f = f.normalized()
	result := Result{
		Billing: Select(r.Pricing.Billing, f), Access: r.Access, RecommendedAPI: r.RecommendedAPI,
		Reference: r.Pricing.Reference, Limits: r.Limits, Registration: registration(r, f.API),
		OutputKinds: r.Modalities.Output, Conditions: r.Pricing.Conditions, Withheld: r.Pricing.Rates.Withheld,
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
			result.RelyOnS = &through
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
		result.Price[i] = selectRows(r.Pricing.Rates.Text, f, func(card *Card) *float64 {
			if card == nil {
				return nil
			}
			return meter(card)
		})
	}
	return result
}

// MatchingOffer returns the lowest-position linked offer, or the lowest-position exact ID.
func (r *Reading) MatchingOffer() *Offer {
	var linked, exact *Offer
	for i := range r.Offers {
		offer := &r.Offers[i]
		if offer.Entry != nil && offer.Entry.Provider == r.Provider && offer.Entry.Model == r.Model &&
			(linked == nil || offer.Position < linked.Position) {
			linked = offer
		}
		if offer.ID == r.Model && (exact == nil || offer.Position < exact.Position) {
			exact = offer
		}
	}
	if linked != nil {
		return linked
	}
	return exact
}

func registration(r *Reading, api *string) Registration {
	var spec API
	if api != nil {
		spec = r.APIs[*api]
	}
	result := Registration{
		InputKinds: r.Modalities.Input, EffortLevels: spec.EffortLevels,
		EffortDefault: spec.EffortDefault, EffortUpdates: spec.EffortUpdates,
	}
	if offer := r.MatchingOffer(); offer != nil {
		if offer.InputModalities != nil {
			result.InputKinds = offer.InputModalities
		}
		if reasoning := offer.Reasoning; result.EffortLevels == nil && reasoning != nil {
			result.EffortLevels = reasoning.Levels
			if reasoning.Supported != nil && !*reasoning.Supported {
				result.EffortLevels = []string{}
			}
		}
	}
	return result
}
