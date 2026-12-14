package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// A note per visit (ut-docs#8120, slice 3). The visit itself is a sale
// already attached to the customer; a note is free text a staff member added
// to it, or to a visit with no sale (a call, a delivery). Rows carry rev,
// updated_at and sync_state so a paid shop's cloud copy can follow (ADR-0255).
// The audit row names the customer and the note id, never the text.

const (
	// MaxVisitNoteRunes bounds one note.
	MaxVisitNoteRunes = 1000
	// MaxVisitNotesPerCustomer bounds how many notes one customer holds.
	MaxVisitNotesPerCustomer = 500
)

var (
	ErrVisitNoteInvalid  = errors.New("visit note: invalid text")
	ErrVisitNoteTooLong  = errors.New("visit note: too long")
	ErrVisitNoteTooMany  = errors.New("visit note: too many notes for this customer")
	ErrVisitNoteSale     = errors.New("visit note: sale is not this customer's")
	ErrVisitNoteNotFound = errors.New("visit note: not found")
)

// CustomerVisitNote is one note.
type CustomerVisitNote struct {
	ID, SaleID, Note, AuthorName, CreatedAt string
}

// AddCustomerVisitNote stores a note for the customer. saleID "" is a note
// about a visit with no sale; otherwise the sale must be one of this
// customer's (live or archived). authorName is the staff member's display name.
func (r *POSRepo) AddCustomerVisitNote(ctx context.Context, customerID, saleID, note, authorName, actorID string) (string, error) {
	if !utf8.ValidString(note) {
		return "", ErrVisitNoteInvalid
	}
	note = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(note, "\r\n", "\n"), "\r", ""))
	if note == "" {
		return "", ErrVisitNoteInvalid
	}
	if utf8.RuneCountInString(note) > MaxVisitNoteRunes {
		return "", ErrVisitNoteTooLong
	}
	if rs := []rune(strings.TrimSpace(authorName)); len(rs) > 100 {
		authorName = string(rs[:100])
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM customers WHERE id = ? AND name <> ''`, customerID).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrCustomerNotFound
		}
		return "", err
	}
	if saleID != "" {
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM sales WHERE id = ? AND customer_id = ? UNION SELECT 1 FROM sales_archive WHERE id = ? AND customer_id = ?`,
			saleID, customerID, saleID, customerID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrVisitNoteSale
		}
		if err != nil {
			return "", err
		}
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM customer_visit_notes WHERE customer_id = ?`, customerID).Scan(&n); err != nil {
		return "", err
	}
	if n >= MaxVisitNotesPerCustomer {
		return "", ErrVisitNoteTooMany
	}
	id := uuid.NewString()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `INSERT INTO customer_visit_notes (id, customer_id, sale_id, note, author_name, created_at, updated_at) VALUES (?,?,?,?,?,?,?)`,
		id, customerID, nullIfEmpty(saleID), note, strings.TrimSpace(authorName), now, now); err != nil {
		return "", fmt.Errorf("add visit note: %w", err)
	}
	// The customer row changed too (a paid shop's cloud copy follows rev).
	if _, err := tx.ExecContext(ctx, `UPDATE customers SET rev = rev + 1, sync_state = CASE WHEN sync_state = 'sent' THEN 'pending' ELSE sync_state END WHERE id = ?`, customerID); err != nil {
		return "", err
	}
	if err := r.InsertAudit(ctx, tx, actorID, "customer", customerID, "customer_visit_note_added", map[string]any{"note_id": id, "has_sale": saleID != ""}, now, ""); err != nil {
		return "", err
	}
	return id, tx.Commit()
}

// EditCustomerVisitNote rewrites the text of one note.
func (r *POSRepo) EditCustomerVisitNote(ctx context.Context, customerID, noteID, note, actorID string) error {
	if !utf8.ValidString(note) {
		return ErrVisitNoteInvalid
	}
	note = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(note, "\r\n", "\n"), "\r", ""))
	if note == "" {
		return ErrVisitNoteInvalid
	}
	if utf8.RuneCountInString(note) > MaxVisitNoteRunes {
		return ErrVisitNoteTooLong
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx, `UPDATE customer_visit_notes SET note = ?, updated_at = ?, rev = rev + 1, sync_state = CASE WHEN sync_state = 'sent' THEN 'pending' ELSE sync_state END WHERE id = ? AND customer_id = ?`, note, now, noteID, customerID)
	if err != nil {
		return fmt.Errorf("edit visit note: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrVisitNoteNotFound
	}
	if _, err := tx.ExecContext(ctx, `UPDATE customers SET rev = rev + 1, sync_state = CASE WHEN sync_state = 'sent' THEN 'pending' ELSE sync_state END WHERE id = ?`, customerID); err != nil {
		return err
	}
	if err := r.InsertAudit(ctx, tx, actorID, "customer", customerID, "customer_visit_note_edited", map[string]any{"note_id": noteID}, now, ""); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteCustomerVisitNote removes one note (a wrong one).
func (r *POSRepo) DeleteCustomerVisitNote(ctx context.Context, customerID, noteID, actorID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `DELETE FROM customer_visit_notes WHERE id = ? AND customer_id = ?`, noteID, customerID)
	if err != nil {
		return fmt.Errorf("delete visit note: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrVisitNoteNotFound
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE customers SET rev = rev + 1, sync_state = CASE WHEN sync_state = 'sent' THEN 'pending' ELSE sync_state END WHERE id = ?`, customerID); err != nil {
		return err
	}
	if err := r.InsertAudit(ctx, tx, actorID, "customer", customerID, "customer_visit_note_deleted", map[string]any{"note_id": noteID}, now, ""); err != nil {
		return err
	}
	return tx.Commit()
}

// ListCustomerVisitNotes returns the customer's notes, newest first.
func (r *POSRepo) ListCustomerVisitNotes(ctx context.Context, customerID string) ([]CustomerVisitNote, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, COALESCE(sale_id,''), note, author_name, created_at FROM customer_visit_notes WHERE customer_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`, customerID, MaxVisitNotesPerCustomer)
	if err != nil {
		return nil, fmt.Errorf("list visit notes: %w", err)
	}
	defer rows.Close()
	var out []CustomerVisitNote
	for rows.Next() {
		var n CustomerVisitNote
		if err := rows.Scan(&n.ID, &n.SaleID, &n.Note, &n.AuthorName, &n.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
