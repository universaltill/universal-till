package main

import (
	"bytes"
	"encoding/json"

	"github.com/universaltill/universal-till/internal/data"
)

// shopTypeMatrixJSONPath is the full shop-type template: ONE fixed key set,
// an explicit value for every key and every shop type. The cloud seed and the
// admin read it; the till seeds its shop_type_default cache from the same data.
const shopTypeMatrixJSONPath = "docs/shop-type-defaults-matrix.json"

type matrixDoc struct {
	Schema          int                          `json:"schema"`
	TemplateVersion int                          `json:"template_version"`
	MinTillVersion  string                       `json:"min_till_version"`
	Keys            []string                     `json:"keys"`
	Types           map[string]map[string]string `json:"types"`
}

func shopTypeMatrixJSON() ([]byte, error) {
	m, err := data.ShopTypeMatrix()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(matrixDoc{Schema: 1, TemplateVersion: data.ShopTypeTemplateVersion,
		MinTillVersion: data.TemplateDefaultMinTillVersion, Keys: data.TemplateKeys(), Types: m}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
