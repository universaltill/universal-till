package reportspec

import "sort"

// Class is one ADR-0153 data class. The values equal ut-cloud's
// internal/aitools.Class, which maps onto this type when it imports the
// module (slice 2 of ut-docs#7947).
type Class string

const (
	ClassSales      Class = "sales"
	ClassCatalog    Class = "catalog"
	ClassStock      Class = "stock"
	ClassCustomers  Class = "customers"
	ClassStaff      Class = "staff"
	ClassTillHealth Class = "till_health"
	ClassShop       Class = "shop"
)

var knownClasses = map[Class]bool{
	ClassSales: true, ClassCatalog: true, ClassStock: true, ClassCustomers: true,
	ClassStaff: true, ClassTillHealth: true, ClassShop: true,
}

// Valid reports whether c is a known class. Anything else fails closed.
func (c Class) Valid() bool { return knownClasses[c] }

// ClassSet is a set of data classes.
type ClassSet map[Class]bool

// NewClassSet builds a set; unknown classes are dropped.
func NewClassSet(cs ...Class) ClassSet {
	s := ClassSet{}
	for _, c := range cs {
		if c.Valid() {
			s[c] = true
		}
	}
	return s
}

// Has reports whether c is in the set.
func (s ClassSet) Has(c Class) bool { return s[c] }

// Sorted lists the members in a stable order.
func (s ClassSet) Sorted() []Class {
	out := make([]Class, 0, len(s))
	for c, in := range s {
		if in {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
