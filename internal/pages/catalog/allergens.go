package catalog

import (
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/allergens"
	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/catalogsync"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The allergen editor (ut-docs#8365, ADR-0269 §9): a panel of its own on the
// item form (the item and its variants) and on /modifiers (one option), with
// its own request, so no item save can touch a declaration, however old the
// till or the page. On the screen every Save sends an edited one first
// (app.js, UT.saveAllergens; X-UT-Allergens tells it the outcome).

type allergenChoice struct {
	Code, Label string
	Checked     bool
}

type allergenRecord struct {
	Kind, ID, Name                string
	State, StateText, Seen        string
	Open                          bool
	Contains, MayContain, Dietary []allergenChoice
}

type allergenPanel struct {
	Target, ItemID                                 string
	Records                                        []allergenRecord
	Saved, Conflict, SyncUnreachable, ListVerified bool
}

// allergenLabel names a code; a code this build has no name for is shown as
// it is, so it is never hidden from the person who saves the form.
func allergenLabel(locale, code string) string {
	key := "allergens.code." + code
	if s := httpx.T(locale, key); s != key {
		return s
	}
	return code
}

func allergenChoices(locale string, list, checked []string) []allergenChoice {
	codes := slices.Clone(list)
	for _, c := range checked {
		if !slices.Contains(codes, c) {
			codes = append(codes, c)
		}
	}
	out := make([]allergenChoice, 0, len(codes))
	for _, c := range codes {
		out = append(out, allergenChoice{Code: c, Label: allergenLabel(locale, c), Checked: slices.Contains(checked, c)})
	}
	return out
}

func newAllergenRecord(locale string, list allergens.List, kind, id, name string, d *allergens.Declaration) allergenRecord {
	rec := allergenRecord{Kind: kind, ID: id, Name: name, Seen: d.Encode(), State: "undeclared", StateText: httpx.T(locale, "allergens.not_declared")}
	cur := allergens.Declaration{}
	if d != nil {
		cur = *d
		rec.State, rec.StateText = "none", httpx.T(locale, "allergens.none_declared")
		if len(cur.Allergens) > 0 {
			names := make([]string, 0, len(cur.Allergens))
			for _, c := range cur.Allergens {
				names = append(names, allergenLabel(locale, c))
			}
			rec.State, rec.StateText = "list", httpx.T(locale, "allergens.contains")+" "+strings.Join(names, ", ")
		}
	}
	rec.Contains = allergenChoices(locale, list.Allergens, cur.Allergens)
	rec.MayContain = allergenChoices(locale, list.Allergens, cur.MayContain)
	rec.Dietary = allergenChoices(locale, allergens.Dietary(), cur.Dietary)
	return rec
}

// allergenForm reads the posted declaration. ok is false when the choice and
// the ticked boxes disagree, or no choice was made.
func allergenForm(r *http.Request) (d *allergens.Declaration, ok bool, err error) {
	contains, may, dietary := r.Form["allergens"], r.Form["may_contain"], r.Form["dietary"]
	switch r.Form.Get("state") {
	case "undeclared":
		return nil, len(contains)+len(may)+len(dietary) == 0, nil
	case "none":
		if len(contains) != 0 {
			return nil, false, nil
		}
	case "list":
		if len(contains) == 0 {
			return nil, false, nil
		}
	default:
		return nil, false, nil
	}
	d, err = allergens.New(contains, may, dietary)
	return d, err == nil, err
}

func allergensOn(d *common.Deps, r *http.Request) bool {
	return d.Db != nil && entitlement.CatalogAllergens(r.Context(), data.NewSettingsRepo(d.Db))
}

func registerAllergens(mux *http.ServeMux, d *common.Deps, allowed func(http.ResponseWriter, *http.Request) bool) {
	cat, repo, mods := data.NewCatalogRepo(d.Db), data.NewAllergenRepo(d.Db), data.NewModifierRepo(d.Db)
	panelFiles := files(filepath.Join("web", "ui", "partials", "allergen_panel.html"))

	render := func(w http.ResponseWriter, r *http.Request, itemID, optionID string, p allergenPanel) {
		ctx, locale := r.Context(), httpx.ResolveLocale(w, r)
		list := allergens.ListFor(d.CurrentState().Country)
		add := func(kind, id, name string) error {
			cur, found, err := repo.Get(ctx, kind, id)
			if err == nil && found {
				p.Records = append(p.Records, newAllergenRecord(locale, list, kind, id, name, cur))
			}
			return err
		}
		err := func() error {
			if optionID != "" {
				name, found, err := mods.OptionName(ctx, optionID)
				if err != nil || !found {
					return err
				}
				return add(data.AllergenOption, optionID, name)
			}
			label, found, err := cat.GetItemLabel(ctx, itemID)
			if err != nil || !found {
				return err
			}
			if err := add(data.AllergenItem, itemID, label.Name); err != nil {
				return err
			}
			variants, err := cat.VariantsForItem(ctx, itemID)
			if err != nil {
				return err
			}
			for _, v := range variants {
				if err := add(data.AllergenVariant, v.ID, v.Name); err != nil {
					return err
				}
			}
			return nil
		}()
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "catalog.error.server", "catalog", err)
			return
		}
		p.Target, p.ItemID, p.ListVerified = "item-allergens", itemID, list.Verified
		if optionID != "" {
			p.Target, p.ItemID = "option-allergens-"+optionID, ""
		}
		if len(p.Records) == 1 {
			p.Records[0].Open = optionID != ""
		}
		p.SyncUnreachable = d.MainTillUnreachable != nil && d.MainTillUnreachable(ctx)
		httpx.RenderWith(panelFiles, httpx.FuncsFor(locale))("allergen_panel", p)(w, r)
	}

	mux.HandleFunc("GET /api/catalog/allergens-panel", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(w, r) {
			return
		}
		if !allergensOn(d, r) {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		render(w, r, strings.TrimSpace(q.Get("item_id")), strings.TrimSpace(q.Get("option_id")), allergenPanel{})
	})

	mux.HandleFunc("POST /api/catalog/allergens", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(w, r) {
			return
		}
		if !allergensOn(d, r) {
			common.LocalizedError(w, r, http.StatusNotFound, "allergens.off")
			return
		}
		if catalogsync.Forward(w, r, d, catalogsync.PlainRefuser) {
			return
		}
		if err := r.ParseForm(); err != nil {
			common.LocalizedError(w, r, http.StatusBadRequest, "catalog.error.invalid_request")
			return
		}
		next, ok, err := allergenForm(r)
		if errors.Is(err, allergens.ErrContradiction) {
			common.LocalizedError(w, r, http.StatusBadRequest, "allergens.error.dietary")
			return
		}
		if !ok {
			common.LocalizedError(w, r, http.StatusBadRequest, "allergens.error.unclear")
			return
		}
		rawSeen := r.Form.Get("seen")
		seen := allergens.Parse(rawSeen)
		if rawSeen != "" && seen == nil {
			common.LocalizedError(w, r, http.StatusBadRequest, "catalog.error.invalid_request")
			return
		}
		kind, id := r.Form.Get("kind"), strings.TrimSpace(r.Form.Get("id"))
		conflict, err := repo.Set(r.Context(), kind, id, seen, next)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "catalog.error.invalid_request", "catalog", err)
			return
		}
		// Who declared what, and when: it is food safety.
		_ = data.NewPOSRepo(d.Db).InsertAudit(r.Context(), nil, auth.UserID(r), kind, id, "allergens_declared",
			map[string]any{"seen": seen, "declared": next, "conflict": conflict}, time.Now().UTC().Format(time.RFC3339), "")
		itemID, optionID := strings.TrimSpace(r.Form.Get("panelItem")), ""
		switch kind {
		case data.AllergenOption:
			itemID, optionID = "", id
		case data.AllergenItem:
			itemID = id
		}
		outcome := "saved"
		if conflict {
			outcome = "conflict"
		}
		w.Header().Set("X-UT-Allergens", outcome)
		render(w, r, itemID, optionID, allergenPanel{Saved: !conflict, Conflict: conflict})
	})
}
