package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/catimport/catalogrules"
)

// Item tags (ut-docs#7870, ADR-0245; migration 143). An item keeps its one
// category and carries a set of free-text tags besides. The shop holds one
// vocabulary (tags, identified by tag_key); item_tags records which item
// carries which tag, in attach order.
//
// Everything is bounded here, the only writer: catalogrules.MaxTagsPerItem
// tags on an item, catalogrules.MaxTagRunes runes in a tag,
// catalogrules.MaxTagsPerShop vocabulary rows. A tag no item carries any
// more is removed with the write that orphaned it, so the vocabulary never
// outgrows what the items use.

// Tag refusal codes (TagError.Code): stable strings a screen, an import
// row issue or an API answer can key its own wording on.
const (
	TagCodeTooMany   = "tags_too_many"
	TagCodeTooLong   = "tag_too_long"
	TagCodeEmpty     = "tag_empty"
	TagCodeBadChar   = "tag_bad_char"
	TagCodeReserved  = "tag_reserved"
	TagCodeVocabFull = "tag_vocab_full"
)

// TagError is a refused tag write. Error() is a plain, owner-readable
// English sentence (the cloud shows a directive's refusal verbatim, as it
// does for every other save_item refusal).
type TagError struct {
	Code  string
	Label string // the refused label, "" for a refusal about the whole set
}

func (e *TagError) Error() string {
	switch e.Code {
	case TagCodeTooMany:
		return fmt.Sprintf("an item can have at most %d tags", catalogrules.MaxTagsPerItem)
	case TagCodeTooLong:
		return fmt.Sprintf("tag %q is longer than %d characters", e.Label, catalogrules.MaxTagRunes)
	case TagCodeEmpty:
		return "a tag must not be blank"
	case TagCodeReserved:
		return fmt.Sprintf(`tag %q must not start with "ut:"`, e.Label)
	case TagCodeVocabFull:
		return fmt.Sprintf("this shop already has %d different tags; reuse an existing one instead of %q", catalogrules.MaxTagsPerShop, e.Label)
	}
	return fmt.Sprintf("tag %q must not contain a comma, a vertical bar, a line break or an invisible character", e.Label)
}

// TagErrorCode maps a catalogrules tag refusal to its TagError code.
func TagErrorCode(err error) string {
	switch {
	case errors.Is(err, catalogrules.ErrTagsTooMany):
		return TagCodeTooMany
	case errors.Is(err, catalogrules.ErrTagTooLong):
		return TagCodeTooLong
	case errors.Is(err, catalogrules.ErrTagEmpty):
		return TagCodeEmpty
	case errors.Is(err, catalogrules.ErrTagReserved):
		return TagCodeReserved
	}
	return TagCodeBadChar
}

// PrepareTags is the strict check of a FULL tag set an operator or a
// directive wrote: every label normalised (catalogrules.NormalizeTagLabel),
// repeats dropped keeping the first spelling, and the first refused label
// or a set over the per-item limit refuses the whole set with a *TagError.
// The result is never nil.
func PrepareTags(labels []string) ([]string, error) {
	out, issues := catalogrules.NormalizeTagSet(labels)
	if len(issues) > 0 {
		is := issues[0]
		code := TagErrorCode(is.Err)
		if code == TagCodeTooMany {
			return nil, &TagError{Code: code}
		}
		return nil, &TagError{Code: code, Label: strings.TrimSpace(is.Label)}
	}
	return out, nil
}

// tagIDNamespace derives a tag's id from its key (uuid v5), so a tag that
// was removed as unused and written again has the same id on every till
// (migration 143's header: a replica's upsert must never meet a UNIQUE
// tag_key held under another id).
var tagIDNamespace = uuid.MustParse("5d1f1c4e-7870-4b6a-9a0e-0245a0245a02")

func tagID(key string) string { return uuid.NewSHA1(tagIDNamespace, []byte(key)).String() }

// TagWrite says who writes a tag set.
type TagWrite int

const (
	// TagWriteLocal is an operator, an import or a directive: the shop's
	// vocabulary limit applies (a new tag past it is TagCodeVocabFull).
	TagWriteLocal TagWrite = iota
	// TagWriteSynced is the cloud catalogue pull applying the cloud's own
	// set (ADR-0162 cloud-master): the cloud already enforced the limit on
	// the shop's vocabulary, and refusing here would fail a row the till
	// must mirror, so only the per-item limit applies.
	TagWriteSynced
)

// ItemTags returns the item's tags as display labels in attach order
// (never nil).
func (*CatalogRepo) ItemTags(ctx context.Context, q SyncQuerier, itemID string) ([]string, error) {
	return itemTagsQ(ctx, q, itemID)
}

// ItemTagsFor is ItemTags read through the repository's own pool.
func (r *CatalogRepo) ItemTagsFor(ctx context.Context, itemID string) ([]string, error) {
	return itemTagsQ(ctx, r.db, itemID)
}

func itemTagsQ(ctx context.Context, q SyncQuerier, itemID string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `
SELECT t.label FROM item_tags it JOIN tags t ON t.id = it.tag_id
 WHERE it.item_id = ? ORDER BY it.position, t.tag_key`, itemID)
	if err != nil {
		return nil, fmt.Errorf("item tags: %w", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var label string
		if err := rows.Scan(&label); err != nil {
			return nil, fmt.Errorf("item tags: %w", err)
		}
		out = append(out, label)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("item tags: %w", err)
	}
	return out, nil
}

// ListItemTags returns every tagged item's tags, item id → display labels
// in attach order. An item without tags has no entry. Bounded by the
// catalogue itself (at most MaxTagsPerItem per item).
func (r *CatalogRepo) ListItemTags(ctx context.Context) (map[string][]string, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT it.item_id, t.label FROM item_tags it JOIN tags t ON t.id = it.tag_id
 ORDER BY it.item_id, it.position, t.tag_key`)
	if err != nil {
		return nil, fmt.Errorf("list item tags: %w", err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var itemID, label string
		if err := rows.Scan(&itemID, &label); err != nil {
			return nil, fmt.Errorf("list item tags: %w", err)
		}
		out[itemID] = append(out[itemID], label)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list item tags: %w", err)
	}
	return out, nil
}

// ListTagVocabulary returns the shop's tags as display labels. An empty
// query lists them all in key order; otherwise the tags whose key contains
// the case-folded query, those starting with it first. limit <= 0 or above
// catalogrules.MaxTagsPerShop means MaxTagsPerShop. The result is never nil.
func (r *CatalogRepo) ListTagVocabulary(ctx context.Context, query string, limit int) ([]string, error) {
	if limit <= 0 || limit > catalogrules.MaxTagsPerShop {
		limit = catalogrules.MaxTagsPerShop
	}
	key := catalogrules.TagKey(strings.Join(strings.Fields(query), " "))
	var rows *sql.Rows
	var err error
	if key == "" {
		rows, err = r.db.QueryContext(ctx, `SELECT label FROM tags ORDER BY tag_key LIMIT ?`, limit)
	} else {
		// instr, not LIKE: the search text is data, never a pattern.
		rows, err = r.db.QueryContext(ctx, `
SELECT label FROM tags WHERE instr(tag_key, ?) > 0
 ORDER BY CASE WHEN instr(tag_key, ?) = 1 THEN 0 ELSE 1 END, tag_key LIMIT ?`, key, key, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("list tags: %w", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var label string
		if err := rows.Scan(&label); err != nil {
			return nil, fmt.Errorf("list tags: %w", err)
		}
		out = append(out, label)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tags: %w", err)
	}
	return out, nil
}

// DeleteUnusedTags removes every tag no item carries and returns how many.
// The tag writes below already do this in their own transaction; this is
// the same sweep for a caller that removed items another way.
func (r *CatalogRepo) DeleteUnusedTags(ctx context.Context) (int64, error) {
	return deleteUnusedTagsTx(ctx, r.db)
}

func deleteUnusedTagsTx(ctx context.Context, q SyncQuerier) (int64, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM tags WHERE NOT EXISTS (SELECT 1 FROM item_tags it WHERE it.tag_id = tags.id)`)
	if err != nil {
		return 0, fmt.Errorf("delete unused tags: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// SetItemTags makes labels the item's FULL tag set (an empty or nil list
// clears it) in one transaction. labels go through PrepareTags; an unknown
// item is ErrItemNotFound.
func (r *CatalogRepo) SetItemTags(ctx context.Context, itemID string, labels []string) error {
	want, err := PrepareTags(labels)
	if err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set item tags: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := r.SetItemTagsTx(ctx, tx, itemID, want, TagWriteLocal); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set item tags: commit: %w", err)
	}
	return nil
}

// CheckItemTags says whether labels could be written as the FULL tag set
// of an item, without writing: the normalised set, or the *TagError a write
// would give. A form checks its tags with this BEFORE it saves the item, so
// a refused tag never leaves a half-saved item behind. itemID is "" for an
// item that does not exist yet.
//
// For an existing item the write is run and rolled back, so the answer is
// the write's own (a tag swapped out at the shop's limit frees its place).
// For a new item only the vocabulary limit can refuse, and it is counted.
func (r *CatalogRepo) CheckItemTags(ctx context.Context, itemID string, labels []string) ([]string, error) {
	want, err := PrepareTags(labels)
	if err != nil {
		return nil, err
	}
	if len(want) == 0 {
		return want, nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("check item tags: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if itemID != "" {
		if _, err := r.SetItemTagsTx(ctx, tx, itemID, want, TagWriteLocal); err != nil {
			return nil, err
		}
		return want, nil
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tags`).Scan(&n); err != nil {
		return nil, fmt.Errorf("check item tags: %w", err)
	}
	for _, label := range want {
		var have int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tags WHERE tag_key = ?`, catalogrules.TagKey(label)).Scan(&have); err != nil {
			return nil, fmt.Errorf("check item tags: %w", err)
		}
		if have > 0 {
			continue
		}
		if n >= catalogrules.MaxTagsPerShop {
			return nil, &TagError{Code: TagCodeVocabFull, Label: label}
		}
		n++
	}
	return want, nil
}

// SetItemTagsTx makes labels the item's FULL tag set inside the caller's
// transaction and reports whether anything was written. labels go through
// PrepareTags again (cheap, and no caller can write an unchecked label).
// A set equal to the stored one, by key and order, writes nothing, so it
// bumps no sync counter and marks nothing for upload. A tag the shop
// already has keeps its first-written spelling.
func (r *CatalogRepo) SetItemTagsTx(ctx context.Context, tx *sql.Tx, itemID string, labels []string, who TagWrite) (bool, error) {
	want, err := PrepareTags(labels)
	if err != nil {
		return false, err
	}
	var one int
	switch err := tx.QueryRowContext(ctx, `SELECT 1 FROM items WHERE id = ?`, itemID).Scan(&one); {
	case err == sql.ErrNoRows:
		return false, ErrItemNotFound
	case err != nil:
		return false, fmt.Errorf("set item tags: %w", err)
	}
	type link struct{ id, key string }
	var cur []link
	rows, err := tx.QueryContext(ctx, `
SELECT t.id, t.tag_key FROM item_tags it JOIN tags t ON t.id = it.tag_id
 WHERE it.item_id = ? ORDER BY it.position, t.tag_key`, itemID)
	if err != nil {
		return false, fmt.Errorf("set item tags: %w", err)
	}
	for rows.Next() {
		var l link
		if err := rows.Scan(&l.id, &l.key); err != nil {
			_ = rows.Close()
			return false, fmt.Errorf("set item tags: %w", err)
		}
		cur = append(cur, l)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return false, fmt.Errorf("set item tags: %w", err)
	}
	wantKeys := make([]string, len(want))
	wanted := make(map[string]bool, len(want))
	for i, l := range want {
		wantKeys[i] = catalogrules.TagKey(l)
		wanted[wantKeys[i]] = true
	}
	same := len(cur) == len(want)
	for i := 0; same && i < len(cur); i++ {
		same = cur[i].key == wantKeys[i]
	}
	if same {
		return false, nil
	}
	// Take the dropped tags off first and sweep the vocabulary, so swapping
	// one tag for a new one at the shop limit frees its place first.
	dropped := false
	for _, l := range cur {
		if wanted[l.key] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM item_tags WHERE item_id = ? AND tag_id = ?`, itemID, l.id); err != nil {
			return false, fmt.Errorf("set item tags: unlink: %w", err)
		}
		dropped = true
	}
	if dropped {
		if _, err := deleteUnusedTagsTx(ctx, tx); err != nil {
			return false, err
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for i, label := range want {
		key := wantKeys[i]
		var id string
		switch err := tx.QueryRowContext(ctx, `SELECT id FROM tags WHERE tag_key = ?`, key).Scan(&id); {
		case err == sql.ErrNoRows:
			if who == TagWriteLocal {
				var n int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tags`).Scan(&n); err != nil {
					return false, fmt.Errorf("set item tags: count: %w", err)
				}
				if n >= catalogrules.MaxTagsPerShop {
					return false, &TagError{Code: TagCodeVocabFull, Label: label}
				}
			}
			id = tagID(key)
			if _, err := tx.ExecContext(ctx, `INSERT INTO tags (id, label, tag_key, created_at) VALUES (?, ?, ?, ?)`, id, label, key, now); err != nil {
				return false, fmt.Errorf("set item tags: add tag: %w", err)
			}
		case err != nil:
			return false, fmt.Errorf("set item tags: %w", err)
		}
		// The WHERE keeps an unmoved link untouched: no UPDATE, no trigger.
		if _, err := tx.ExecContext(ctx, `
INSERT INTO item_tags (item_id, tag_id, position) VALUES (?, ?, ?)
ON CONFLICT (item_id, tag_id) DO UPDATE SET position = excluded.position
 WHERE item_tags.position <> excluded.position`, itemID, id, i); err != nil {
			return false, fmt.Errorf("set item tags: link: %w", err)
		}
	}
	return true, nil
}

// AddItemTagsTx adds labels to the item's tags and never removes one: the
// import rule (ADR-0245: an import adds tags, as it adds barcodes). labels
// must already be normalised. A label the item has is skipped silently;
// one that does not fit — the item is at its limit, or the shop's
// vocabulary is full — is returned in skipped with its *TagError and the
// rest are still added, so one tag never fails a row.
func (r *CatalogRepo) AddItemTagsTx(ctx context.Context, tx *sql.Tx, itemID string, labels []string) (skipped []*TagError, err error) {
	if len(labels) == 0 {
		return nil, nil
	}
	cur, err := r.ItemTags(ctx, tx, itemID)
	if err != nil {
		return nil, err
	}
	have := make(map[string]bool, len(cur))
	for _, l := range cur {
		have[catalogrules.TagKey(l)] = true
	}
	next := append([]string(nil), cur...)
	for _, label := range labels {
		key := catalogrules.TagKey(label)
		if have[key] {
			continue
		}
		if len(next) >= catalogrules.MaxTagsPerItem {
			skipped = append(skipped, &TagError{Code: TagCodeTooMany, Label: label})
			continue
		}
		// A new vocabulary row needs a free place; checked per label so the
		// labels before it are still added.
		var exists, n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tags WHERE tag_key = ?`, key).Scan(&exists); err != nil {
			return nil, fmt.Errorf("add item tags: %w", err)
		}
		if exists == 0 {
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tags`).Scan(&n); err != nil {
				return nil, fmt.Errorf("add item tags: %w", err)
			}
			pending := 0
			for _, l := range next[len(cur):] {
				var e int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tags WHERE tag_key = ?`, catalogrules.TagKey(l)).Scan(&e); err != nil {
					return nil, fmt.Errorf("add item tags: %w", err)
				}
				if e == 0 {
					pending++
				}
			}
			if n+pending >= catalogrules.MaxTagsPerShop {
				skipped = append(skipped, &TagError{Code: TagCodeVocabFull, Label: label})
				continue
			}
		}
		have[key] = true
		next = append(next, label)
	}
	if len(next) == len(cur) {
		return skipped, nil
	}
	if _, err := r.SetItemTagsTx(ctx, tx, itemID, next, TagWriteLocal); err != nil {
		return nil, err
	}
	return skipped, nil
}
