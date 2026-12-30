package readings

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MoeForge/moego/json"
)

// ValidProvider reports whether id has the syntax of a providers.dev provider ID: lower-case letters and digits,
// and after the first character also '.', '_' and '-'.
func ValidProvider(id string) bool { return validProvider(id) }

func validProvider(id string) bool {
	for i := range len(id) {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || i > 0 && (c == '.' || c == '_' || c == '-')) {
			return false
		}
	}
	return id != ""
}

func decode[T any](body []byte) (T, error) {
	var value T
	var document any
	if err := json.Unmarshal(body, &document); err != nil {
		return value, err
	}
	if err := checkWire(document, reflect.TypeFor[T](), "", false); err != nil {
		return value, err
	}
	err := json.Unmarshal(body, &value)
	return value, err
}

type wireField struct {
	name, rule string
	typ        reflect.Type
	optional   bool
}

var wireSchemas sync.Map // Go struct type to the projected JSON keys

func wireFields(typ reflect.Type) []wireField {
	if fields, ok := wireSchemas.Load(typ); ok {
		return fields.([]wireField)
	}
	var fields []wireField
	for _, field := range reflect.VisibleFields(typ) {
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name != "" && name != "-" {
			optional := options == "omitempty" || options == "omitzero"
			fields = append(fields, wireField{name, field.Tag.Get("wire"), field.Type, optional})
		}
	}
	wireSchemas.Store(typ, fields)
	return fields
}

// checkWire covers presence and nullability before decoding typed values. The
// projection remains open to evidence fields the reader doesn't consume.
func checkWire(value any, typ reflect.Type, rule string, optional bool) error {
	if typ == reflect.TypeFor[json.RawMessage]() {
		return nil
	}
	if rule == "null" { // a field that is present only as null
		if value != nil {
			return fmt.Errorf("expected null")
		}
		return nil
	}
	nullable := typ.Kind() == reflect.Pointer
	if nullable {
		typ = typ.Elem()
	}
	if rules, found := strings.CutPrefix(rule, "nullable"); found {
		nullable = true
		rule = strings.TrimPrefix(rules, ",")
	}
	if value == nil {
		if nullable && !optional {
			return nil
		}
		return fmt.Errorf("unexpected null")
	}
	switch typ.Kind() {
	case reflect.Struct:
		fields, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("expected object")
		}
		known := wireFields(typ)
		for _, field := range known {
			item, present := fields[field.name]
			if !present {
				if field.optional {
					continue
				}
				return fmt.Errorf("missing %s", field.name)
			}
			fieldRule := field.rule
			if field.name == "value" && fieldRule == "" {
				fieldRule = rule // a table's value constraint is declared on the table field
			}
			if err := checkWire(item, field.typ, fieldRule, field.optional); err != nil {
				return fmt.Errorf("%s: %w", field.name, err)
			}
		}
		for key := range fields {
			if slices.ContainsFunc(known, func(f wireField) bool { return key == f.name }) {
				continue
			}
			if typ == reflect.TypeFor[When]() || typ == reflect.TypeFor[Window]() || typ == reflect.TypeFor[DateRange]() ||
				slices.ContainsFunc(known, func(f wireField) bool { return strings.EqualFold(key, f.name) }) {
				return fmt.Errorf("unexpected key %q", key)
			}
		}
	case reflect.Slice:
		items, ok := value.([]any)
		if !ok {
			return fmt.Errorf("expected array")
		}
		for i, item := range items {
			if err := checkWire(item, typ.Elem(), rule, false); err != nil {
				return fmt.Errorf("[%d]: %w", i, err)
			}
		}
	case reflect.Map:
		items, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("expected object")
		}
		for key, item := range items {
			if key == "" {
				return fmt.Errorf("empty map key")
			}
			if err := checkWire(item, typ.Elem(), rule, false); err != nil {
				return fmt.Errorf("[%q]: %w", key, err)
			}
		}
	case reflect.String:
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("expected string")
		}
		if err := checkText(text, rule); err != nil {
			return err
		}
	case reflect.Int, reflect.Int64, reflect.Float64:
		number, ok := value.(float64)
		if !ok || math.IsNaN(number) || math.IsInf(number, 0) || number < 0 || rule == "positive" && number == 0 ||
			typ.Kind() != reflect.Float64 && (number > maxSafeInteger || math.Trunc(number) != number) {
			return fmt.Errorf("invalid number")
		}
	case reflect.Bool:
		flag, ok := value.(bool)
		if !ok {
			return fmt.Errorf("expected boolean")
		}
		if rule == "true" && !flag { // a flag the contract states only as true
			return fmt.Errorf("expected true")
		}
	}
	return nil
}

func checkText(value, rule string) error {
	switch rule {
	case "":
		return nil
	case "day":
		if day, err := time.Parse(time.DateOnly, value); err == nil && day.Format(time.DateOnly) == value {
			return nil
		}
	case "nonempty":
		if value != "" {
			return nil
		}
	case "nonblank":
		if strings.TrimSpace(value) != "" {
			return nil
		}
	default:
		if slices.Contains(strings.Split(rule, "|"), value) {
			return nil
		}
	}
	return fmt.Errorf("invalid string %q", value)
}

func (when When) validate() error {
	if w := when.UTCWindow; w != nil {
		days := slices.Compact(slices.Sorted(slices.Values(w.Days)))
		if len(days) == 0 || len(days) != len(w.Days) || days[0] < 1 || days[len(days)-1] > 7 ||
			w.Start >= w.End || w.End > 1440 {
			return fmt.Errorf("invalid UTC window")
		}
	}
	if d := when.DateRange; d != nil && (d.From == nil && d.Until == nil || d.From != nil && d.Until != nil && *d.From >= *d.Until) {
		return fmt.Errorf("invalid date range")
	}
	return nil
}

func predicateKey(when When) (string, error) {
	if w := when.UTCWindow; w != nil {
		canonical := *w
		canonical.Days = slices.Sorted(slices.Values(w.Days))
		when.UTCWindow = &canonical
	}
	data, err := json.Marshal(when)
	return string(data), err
}

func validateTable[T any](table Table[T]) error {
	seen := map[string]bool{}
	batches := map[string]bool{}
	for i, row := range table {
		if err := row.When.validate(); err != nil {
			return fmt.Errorf("row %d: %w", i, err)
		}
		key, err := predicateKey(row.When)
		if err != nil {
			return err
		}
		if seen[key] || key == "{}" && i+1 < len(table) {
			return fmt.Errorf("duplicate predicate or early unconditional rule at row %d", i)
		}
		seen[key] = true
		if row.When.Batch != nil {
			scope := row.When
			scope.Batch = nil
			parent, err := predicateKey(scope)
			if err != nil {
				return err
			}
			if batch, ok := batches[parent]; ok && batch != *row.When.Batch {
				return fmt.Errorf("batch partition lacks a scoped fallback at row %d", i)
			}
			batches[parent] = *row.When.Batch
		}
	}
	return nil
}

func (r Rates) validate() error {
	if err := validateTable(r.Text); err != nil {
		return fmt.Errorf("text rates: %w", err)
	}
	for _, meter := range r.Other {
		if err := validateTable(meter.Rates); err != nil {
			return fmt.Errorf("meter %s: %w", meter.Meter, err)
		}
	}
	return nil
}

// validate requires hits and checks together, hits never above checks.
func (c CheckCounts) validate() error {
	if (c.Hits == nil) != (c.Checks == nil) || c.Hits != nil && *c.Hits > *c.Checks {
		return fmt.Errorf("invalid cache checks")
	}
	return nil
}

func (r *Reading) validate() error {
	for name, list := range map[string][]string{"variants": r.Variants, "apis": r.APIs, "service_tiers": r.ServiceTiers} {
		if list != nil && len(list) == 0 { // present lists are never empty
			return fmt.Errorf("empty %s", name)
		}
	}
	for api := range r.EffortUpdates {
		if !slices.Contains(r.APIs, api) {
			return fmt.Errorf("effort update for unlisted API %q", api)
		}
	}
	if err := r.Price.Rates.validate(); err != nil {
		return err
	}
	if err := validateTable(r.Price.Billing); err != nil {
		return fmt.Errorf("billing: %w", err)
	}
	if ref := r.Price.Reference; ref != nil {
		switch {
		case ref.Status == "known" && ref.Ref != nil && ref.Reason == nil:
			if _, _, valid := ref.Ref.split(); !valid {
				return fmt.Errorf("invalid reference")
			}
			if err := ref.Rates.validate(); err != nil {
				return fmt.Errorf("reference rates: %w", err)
			}
		case ref.Status == "unknown" && ref.Ref == nil && ref.Reason != nil && !ref.OwnRates():
		default:
			return fmt.Errorf("invalid reference")
		}
	}
	if err := validateTable(r.Cache.Regimes); err != nil {
		return fmt.Errorf("cache regimes: %w", err)
	}
	checkProfile := func(id *string) error {
		if id != nil {
			if _, ok := r.Cache.Profiles[*id]; !ok {
				return fmt.Errorf("unknown cache profile %q", *id)
			}
		}
		return nil
	}
	for id, profile := range r.Cache.Profiles {
		if err := profile.CheckCounts.validate(); err != nil {
			return fmt.Errorf("cache profile %q: %w", id, err)
		}
		for client, through := range profile.Through {
			if err := through.CheckCounts.validate(); err != nil {
				return fmt.Errorf("cache profile %q through %q: %w", id, client, err)
			}
		}
	}
	for _, id := range []*string{r.Cache.ShortProfile, r.Cache.LongProfile} {
		if err := checkProfile(id); err != nil {
			return err
		}
	}
	for _, row := range r.Cache.Regimes {
		if err := checkProfile(row.Value); err != nil {
			return err
		}
	}
	if retention := r.Cache.Retention; retention != nil {
		if len(retention.Options) == 0 {
			return fmt.Errorf("cache retention without options")
		}
		for _, option := range retention.Options {
			if err := option.When.validate(); err != nil {
				return err
			}
			if err := checkProfile(&option.Profile); err != nil {
				return err
			}
		}
	}
	return nil
}
