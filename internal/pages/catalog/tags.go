package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/universaltill/universal-till/catimport/catalogrules"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
)

// Item tags on the item form (ut-docs#7870, ADR-0246).

const (
	// tagSuggestDefault is how many vocabulary matches the tag editor's
	// type-ahead gets when it names no limit; tagSuggestMax is the most any
	// caller gets (the whole vocabulary: catalogrules.MaxTagsPerShop).
	tagSuggestDefault = 20
	tagSuggestMax     = catalogrules.MaxTagsPerShop
	// tagsFieldMaxBytes bounds the form's "tags" field before it is decoded:
	// far above 20 tags of 40 runes, far below anything costly to parse.
	tagsFieldMaxBytes = 16 << 10
)

// formTags reads the item form's "tags" field: a JSON array of labels, the
// item's FULL tag set. ok is false when the form has no such field (an
// older page, another client): the item's tags are then left as they are.
// An empty array clears them. The labels are not checked here.
func formTags(r *http.Request) (labels []string, ok bool, err error) {
	vals, present := r.Form["tags"]
	if !present || len(vals) == 0 {
		return nil, false, nil
	}
	raw := strings.TrimSpace(vals[0])
	if len(raw) > tagsFieldMaxBytes {
		return nil, false, &data.TagError{Code: data.TagCodeTooMany}
	}
	if raw == "" {
		return []string{}, true, nil
	}
	if err := json.Unmarshal([]byte(raw), &labels); err != nil {
		return nil, false, errors.New("tags must be a JSON array of text")
	}
	// A blank entry says nothing; it is not a tag to refuse.
	kept := make([]string, 0, len(labels))
	for _, l := range labels {
		if strings.TrimSpace(l) != "" {
			kept = append(kept, l)
		}
	}
	return kept, true, nil
}

// tagErrorText words a refused tag write for the operator, in their
// language; any other error gets the catalogue's generic line (the caller
// logs it).
func tagErrorText(locale string, err error) string {
	var te *data.TagError
	if !errors.As(err, &te) {
		return httpx.T(locale, "catalog.error.invalid_request")
	}
	switch te.Code {
	case data.TagCodeTooMany:
		return fmt.Sprintf(httpx.T(locale, "catalog.tags.limit_items"),
			httpx.LocalizeDigits(strconv.Itoa(catalogrules.MaxTagsPerItem), locale))
	case data.TagCodeTooLong:
		return httpx.T(locale, "catalog.tags.too_long")
	case data.TagCodeReserved:
		return httpx.T(locale, "catalog.tags.reserved")
	case data.TagCodeVocabFull:
		return httpx.T(locale, "catalog.tags.vocab_full")
	}
	return httpx.T(locale, "catalog.tags.bad_char")
}

// tagSuggestLimit reads ?limit= for the vocabulary endpoint: 1..tagSuggestMax,
// tagSuggestDefault when absent or not a number in that range.
func tagSuggestLimit(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 1 {
		return tagSuggestDefault
	}
	if n > tagSuggestMax {
		return tagSuggestMax
	}
	return n
}

// tagsJSON is a tag list as the JSON the page scripts read (never "null").
func tagsJSON(tags []string) string {
	if tags == nil {
		tags = []string{}
	}
	b, err := json.Marshal(tags)
	if err != nil {
		return "[]"
	}
	return string(b)
}
