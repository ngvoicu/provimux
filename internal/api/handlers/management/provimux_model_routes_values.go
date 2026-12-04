package management

import "github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"

// Provimux: what model-routes tells of a route's and a model's window, output limit and levels (prices-and-cache.md
// 4.0): the values of the entries named, read as providers.dev publishes them, else null. The registry's values shape
// the requests the gateway sends and are not told here.

// provimuxRouteRefs are the entries a route names: those its answers named (every key's), else the one the gateway
// expects; none without either.
func provimuxRouteRefs(route provimuxRoute) []string {
	var refs []string
	if route.Answered != nil {
		for _, item := range *route.Answered {
			if item.Entry != nil && *item.Entry != "" {
				refs = append(refs, *item.Entry)
			}
		}
	}
	if len(refs) == 0 && route.Expected != nil && route.Expected.Ref != "" {
		refs = []string{route.Expected.Ref}
	}
	return refs
}

// provimuxRouteValues are a route's limits and levels from its entries; null where none is named or none states one.
func provimuxRouteValues(catalog *readings.Catalog, refs []string) (provimuxLimits, *provimuxReasoning) {
	if len(refs) == 0 {
		return provimuxLimits{}, nil
	}
	values := catalog.ValuesOf(refs)
	limits := provimuxLimits{Context: values.Window, Output: values.MaxOutput}
	if !values.LevelsKnown {
		return limits, nil
	}
	return limits, &provimuxReasoning{Levels: append([]string{}, values.Levels...)}
}

// provimuxModelLimits is a model's limits over its routes by R8: unknown where one route names no entry.
func provimuxModelLimits(catalog *readings.Catalog, routes []provimuxRoute) provimuxLimits {
	var refs []string
	for _, route := range routes {
		named := provimuxRouteRefs(route)
		if len(named) == 0 {
			return provimuxLimits{}
		}
		refs = append(refs, named...)
	}
	if len(refs) == 0 {
		return provimuxLimits{}
	}
	values := catalog.ValuesOf(refs)
	return provimuxLimits{Context: values.Window, Output: values.MaxOutput}
}
