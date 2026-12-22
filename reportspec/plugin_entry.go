package reportspec

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// A report plugin (ADR-0280) carries each definition as one manifest entry of
// type PluginEntryType whose config holds exactly PluginConfigKey: the
// definition in the template-file shape. Entries are already signed and
// mirrored by ut-cloud, so no manifest change is needed.
const (
	PluginEntryType = "report"
	PluginConfigKey = "definition"
)

// DefinitionFromEntryConfig decodes a report entry's config JSON strictly:
// one object with exactly the key "definition", decoded by DecodeDefinition
// (which also returns the header with ErrNeedsNewerCatalogue for a newer
// catalogue). It does not Validate: callers do, as for every source.
func DefinitionFromEntryConfig(configJSON []byte) (Definition, error) {
	if len(configJSON) > MaxDefinitionJSONBytes+64 {
		return Definition{}, bad("report entry: config too large")
	}
	var cfg map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(configJSON))
	if err := dec.Decode(&cfg); err != nil {
		return Definition{}, bad("report entry: config is not an object")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Definition{}, bad("report entry: trailing data")
	}
	raw, ok := cfg[PluginConfigKey]
	if !ok || len(cfg) != 1 {
		return Definition{}, bad("report entry: config must hold exactly %q", PluginConfigKey)
	}
	return DecodeDefinition(raw)
}

// EntryConfig is the config of a report entry carrying d.
func EntryConfig(d Definition) (map[string]any, error) {
	raw, err := CanonicalDefinition(d)
	if err != nil {
		return nil, err
	}
	var def map[string]any
	if err := json.Unmarshal(raw, &def); err != nil {
		return nil, err
	}
	return map[string]any{PluginConfigKey: def}, nil
}
