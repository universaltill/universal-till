package data

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Staff on sale lines (ut-docs#7941, owner 2026-12-06; migration 144).
//
// A shop keeps a small roster of staff: the people who DO the work (cut the
// hair, serve the table) as opposed to the cashier who rings it up. A staff
// member is NOT a till user: no PIN, no login, no role. A sell-screen line
// can carry one, and the sale line keeps both the id and a name snapshot.

// KeyAskStaff is the shop-wide "ask who did it when an item is added" switch
// (sell.ask_staff, off by default). An item overrides it with items.ask_staff.
const KeyAskStaff = "sell.ask_staff"

// KeyCashierQuickAdd is the shop-wide switch that lets a cashier add a
// customer (name, phone, optional email) at the sale screen (ut-docs#8120).
// A service shop starts with it ON; every other type starts OFF.
const KeyCashierQuickAdd = "customers.cashier_quick_add"

// MaxStaffNameRunes bounds a staff name (a picker button has to hold it).
const MaxStaffNameRunes = 40

// MaxStaff bounds the roster (a picker has to stay usable on a touch screen).
const MaxStaff = 60

// Staff is one roster entry.
type Staff struct {
	ID     string
	Name   string
	Active bool
	Sort   int
}

// Staff errors.
var (
	ErrStaffNameEmpty   = errors.New("staff name is empty")
	ErrStaffNameTooLong = errors.New("staff name is too long")
	ErrStaffNameTaken   = errors.New("a staff member with this name exists")
	ErrStaffRosterFull  = errors.New("staff roster is full")
	ErrStaffNotFound    = errors.New("staff member not found")
)

// StaffRepo reads and writes the staff roster.
type StaffRepo struct{ db *sql.DB }

// NewStaffRepo returns the roster repository.
func NewStaffRepo(db *sql.DB) *StaffRepo { return &StaffRepo{db: db} }

func normStaffName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		return "", ErrStaffNameEmpty
	}
	if utf8.RuneCountInString(name) > MaxStaffNameRunes {
		return "", ErrStaffNameTooLong
	}
	return name, nil
}

// List returns the roster in picker order; activeOnly drops deactivated staff.
func (r *StaffRepo) List(ctx context.Context, activeOnly bool) ([]Staff, error) {
	q := `SELECT id, name, active, sort FROM staff`
	if activeOnly {
		q += ` WHERE active = 1`
	}
	q += ` ORDER BY sort, name COLLATE NOCASE, id`
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Staff
	for rows.Next() {
		var s Staff
		var active int
		if err := rows.Scan(&s.ID, &s.Name, &active, &s.Sort); err != nil {
			return nil, err
		}
		s.Active = active != 0
		out = append(out, s)
	}
	return out, rows.Err()
}

// Get returns one staff member by id.
func (r *StaffRepo) Get(ctx context.Context, id string) (Staff, error) {
	var s Staff
	var active int
	err := r.db.QueryRowContext(ctx, `SELECT id, name, active, sort FROM staff WHERE id = ?`, id).
		Scan(&s.ID, &s.Name, &active, &s.Sort)
	if errors.Is(err, sql.ErrNoRows) {
		return Staff{}, ErrStaffNotFound
	}
	if err != nil {
		return Staff{}, err
	}
	s.Active = active != 0
	return s, nil
}

// Create adds a staff member at the end of the picker order. Names are unique
// case-insensitively so two buttons never look the same.
func (r *StaffRepo) Create(ctx context.Context, name string) (Staff, error) {
	name, err := normStaffName(name)
	if err != nil {
		return Staff{}, err
	}
	var n, maxSort int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(sort), 0) FROM staff`).Scan(&n, &maxSort); err != nil {
		return Staff{}, err
	}
	if n >= MaxStaff {
		return Staff{}, ErrStaffRosterFull
	}
	if taken, err := r.nameTaken(ctx, name, ""); err != nil {
		return Staff{}, err
	} else if taken {
		return Staff{}, ErrStaffNameTaken
	}
	s := Staff{ID: uuid.NewString(), Name: name, Active: true, Sort: maxSort + 1}
	if _, err := r.db.ExecContext(ctx, `INSERT INTO staff (id, name, active, sort) VALUES (?, ?, 1, ?)`, s.ID, s.Name, s.Sort); err != nil {
		return Staff{}, err
	}
	return s, nil
}

// Rename changes a staff member's name. Past sale lines keep the name they
// were written with (a snapshot), so history never rewrites.
func (r *StaffRepo) Rename(ctx context.Context, id, name string) error {
	name, err := normStaffName(name)
	if err != nil {
		return err
	}
	if taken, err := r.nameTaken(ctx, name, id); err != nil {
		return err
	} else if taken {
		return ErrStaffNameTaken
	}
	res, err := r.db.ExecContext(ctx, `UPDATE staff SET name = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, name, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrStaffNotFound
	}
	return nil
}

// SetActive switches a staff member on or off the picker. Nothing is ever
// deleted: past lines still point at the id.
func (r *StaffRepo) SetActive(ctx context.Context, id string, active bool) error {
	a := 0
	if active {
		a = 1
	}
	res, err := r.db.ExecContext(ctx, `UPDATE staff SET active = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, a, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrStaffNotFound
	}
	return nil
}

func (r *StaffRepo) nameTaken(ctx context.Context, name, exceptID string) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM staff WHERE name = ? COLLATE NOCASE AND id <> ?`, name, exceptID).Scan(&n)
	return n > 0, err
}

// ItemAskStaff returns the item's own "ask who did it" override: nil = follow
// the shop setting, true = always ask, false = never ask.
func (r *StaffRepo) ItemAskStaff(ctx context.Context, itemID string) (*bool, error) {
	if itemID == "" {
		return nil, nil
	}
	var v sql.NullInt64
	err := r.db.QueryRowContext(ctx, `SELECT ask_staff FROM items WHERE id = ?`, itemID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !v.Valid {
		return nil, nil
	}
	b := v.Int64 != 0
	return &b, nil
}

// SetItemAskStaff stores the item's override; nil clears it (follow the shop).
func (r *StaffRepo) SetItemAskStaff(ctx context.Context, itemID string, v *bool) error {
	var arg any
	if v != nil {
		if *v {
			arg = 1
		} else {
			arg = 0
		}
	}
	_, err := r.db.ExecContext(ctx, `UPDATE items SET ask_staff = ? WHERE id = ?`, arg, itemID)
	return err
}

// ShopAsksStaff reports the shop-wide switch; a missing or unparseable value
// is the default, false.
func (r *SettingsRepo) ShopAsksStaff(ctx context.Context) (bool, error) {
	v, ok, err := r.Get(ctx, KeyAskStaff)
	if err != nil || !ok {
		return false, err
	}
	b, perr := strconv.ParseBool(v)
	if perr != nil {
		return false, nil
	}
	return b, nil
}

// ShouldAskStaff is the one rule: the item's own override wins, else the shop
// setting; and there must be at least one active staff member to pick from
// (no roster = never block or nag a sale).
func ShouldAskStaff(itemOverride *bool, shopAsks bool, activeStaff int) bool {
	if activeStaff <= 0 {
		return false
	}
	if itemOverride != nil {
		return *itemOverride
	}
	return shopAsks
}
