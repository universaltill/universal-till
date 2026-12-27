// Package localetag is the one spelling a locale tag is compared in. A leaf
// package: internal/data needs it and cannot import internal/config.
package localetag

import (
	"strings"
	"sync/atomic"
)

// A locale tag is compared in one spelling: lower case with "-"
// (ut-docs#8880), so "ar-QA", "ar_qa" and the pack file "ar-qa.json" are one
// language. Stored settings keep whatever spelling they were saved with.

// localeMemo remembers the normalised form of the spellings seen, so T (many
// calls per render, often with "en-US" or "ar-QA") does not allocate. Copy on
// write; bounded because a ?lang= value is client-controlled.
var localeMemo atomic.Pointer[map[string]string]

const (
	localeMemoMax    = 64
	localeMemoTagMax = 35 // longer than any BCP 47 tag in real use
)

// Normalize returns tag in lower case with "-" separators. An already
// normalised tag is returned as it is.
func Normalize(tag string) string {
	i := 0
	for i < len(tag) && tag[i] != '_' && (tag[i] < 'A' || tag[i] > 'Z') {
		i++
	}
	if i == len(tag) {
		return tag
	}
	old := localeMemo.Load()
	if old != nil {
		if v, ok := (*old)[tag]; ok {
			return v
		}
	}
	v := strings.ReplaceAll(strings.ToLower(tag), "_", "-")
	if len(tag) <= localeMemoTagMax && (old == nil || len(*old) < localeMemoMax) {
		next := map[string]string{strings.Clone(tag): v}
		if old != nil {
			for k, o := range *old {
				next[k] = o
			}
		}
		localeMemo.CompareAndSwap(old, &next) // a lost race is only a re-computation
	}
	return v
}
