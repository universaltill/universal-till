package reportspec

// The my. report builder (ADR-0230 dark switch my_report_builder_enabled)
// added to this catalogue: the sales_vat dataset, and the till dimension and
// filter of sales_items and sales_payments. The builder's own routes are
// gated by the switch; the live AI assistant tools read the same catalogue,
// so they see those additions only while the switch is on. Off, they accept
// exactly the catalogue they accepted before the builder.

// builderOnlyDatasets are datasets the assistant does not know while the
// switch is off.
var builderOnlyDatasets = map[string]bool{"sales_vat": true}

// builderOnlyDims are, per dataset, dimensions (group-by and filter) the
// assistant does not know while the switch is off.
var builderOnlyDims = map[string]map[string]bool{
	"sales_items":    {"till": true},
	"sales_payments": {"till": true},
}

// AssistantDatasets is the catalogue as the AI assistant tools see it:
// all of Datasets while builderOn, else without the builder's additions.
func AssistantDatasets(builderOn bool) []Dataset {
	if builderOn {
		return Datasets
	}
	out := make([]Dataset, 0, len(Datasets))
	for _, d := range Datasets {
		if builderOnlyDatasets[d.ID] {
			continue
		}
		hide := builderOnlyDims[d.ID]
		if len(hide) == 0 {
			out = append(out, d)
			continue
		}
		c := d
		c.Dims = nil
		for _, x := range d.Dims {
			if !hide[x.Name] {
				c.Dims = append(c.Dims, x)
			}
		}
		c.Filterable = nil
		for _, f := range d.Filterable {
			if !hide[f] {
				c.Filterable = append(c.Filterable, f)
			}
		}
		out = append(out, c)
	}
	return out
}

// ValidateFor is Validate for the AI assistant tools: while builderOn is
// false, a spec naming a builder addition is refused as if it were unknown.
func (s Spec) ValidateFor(builderOn bool) error {
	if !builderOn {
		if builderOnlyDatasets[s.Dataset] {
			return bad("unknown dataset")
		}
		if hide := builderOnlyDims[s.Dataset]; len(hide) > 0 {
			for _, g := range s.GroupBy {
				if hide[g] {
					return bad("group_by: %q is not a dimension of %s (or repeated)", short(g), s.Dataset)
				}
			}
			for _, o := range s.GroupByOptions {
				if hide[o] {
					return bad("group_by_options: %q unknown", short(o))
				}
			}
			for _, f := range s.Filters {
				if hide[f.Dim] {
					return bad("filters: %q is not filterable on %s (or repeated)", short(f.Dim), s.Dataset)
				}
			}
		}
	}
	return s.Validate()
}

// ValidateFor is Validate for the AI assistant tools (see Spec.ValidateFor).
func (t Template) ValidateFor(builderOn bool) error {
	if err := t.Validate(); err != nil {
		return err
	}
	return t.Spec.ValidateFor(builderOn)
}
