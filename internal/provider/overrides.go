package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// The overrides attribute is a map from a Hindsight config key to that
// value's JSON text, as jsonencode() writes it. These helpers keep the
// JSON handling out of the framework plumbing so it can be tested alone.

// canonicalJSON parses text and writes it back compact with sorted object
// keys, which is also what jsonencode() produces.
func canonicalJSON(text []byte) (string, error) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(text))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	out, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// jsonEqual says whether two JSON texts hold the same value. Numbers
// compare by value, so 1 and 1.0 are equal.
func jsonEqual(a, b []byte) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

// validateValue refuses text that is not one JSON value, and JSON null:
// a key is cleared by leaving it out of the map.
func validateValue(key, text string) error {
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return fmt.Errorf("overrides[%q] is not JSON text (wrap the value in jsonencode()): %v", key, err)
	}
	if v == nil {
		return fmt.Errorf("overrides[%q] is null; leave the key out to clear it", key)
	}
	return nil
}

// renamedKeys mirrors _RENAMED_CONFIG_KEYS in hindsight_api/config.py
// (v1.3.1): the old name is accepted on write and stored under the new one.
var renamedKeys = map[string]string{"knowledge_page_default_trigger": "page_default_trigger"}

// validateKey refuses a key Hindsight would store under another name.
// normalize_config_key in hindsight_api/config.py (v1.3.1) strips a
// HINDSIGHT_API_ prefix, lowercases and applies the renames, and GET
// reports the normalized key, so a key written any other way would never
// read back and would plan a change on every run.
func validateKey(key string) error {
	norm := strings.ToLower(strings.TrimPrefix(key, "HINDSIGHT_API_"))
	if n, ok := renamedKeys[norm]; ok {
		norm = n
	}
	if norm != key {
		return fmt.Errorf("overrides key %q is stored by Hindsight as %q; use that name", key, norm)
	}
	return nil
}

// buildPatch is the PATCH body's updates that take the bank from prior
// (the managed keys tofu last wrote, possibly empty) to planned: every
// planned key, and null for each prior key no longer planned. Sending
// every planned key, changed or not, also repairs drift in one call.
func buildPatch(prior, planned map[string]string) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(planned)+len(prior))
	for k, v := range planned {
		out[k] = json.RawMessage(v)
	}
	for k := range prior {
		if _, ok := planned[k]; !ok {
			out[k] = json.RawMessage("null")
		}
	}
	return out
}

// clearPatch nulls every managed key, which hands each back to the
// tenant or server default. It never touches keys tofu does not manage.
func clearPatch(managed map[string]string) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(managed))
	for k := range managed {
		out[k] = json.RawMessage("null")
	}
	return out
}

// reconcile builds what Read stores for the managed keys from the server's
// overrides. A key whose server value equals the state's keeps the state's
// text, so formatting never shows as a diff. A key whose value differs
// takes the server's canonical text, and a key the server no longer holds
// drops out, so a control-panel edit shows in the plan as a change back.
// unmanaged lists every other override on the bank, canonicalized.
func reconcile(state map[string]string, server map[string]json.RawMessage) (managed, unmanaged map[string]string, err error) {
	managed = map[string]string{}
	unmanaged = map[string]string{}
	for k, raw := range server {
		if string(bytes.TrimSpace(raw)) == "null" {
			continue
		}
		if have, ok := state[k]; ok {
			if jsonEqual([]byte(have), raw) {
				managed[k] = have
				continue
			}
			c, cerr := canonicalJSON(raw)
			if cerr != nil {
				return nil, nil, fmt.Errorf("override %q from Hindsight is not JSON: %v", k, cerr)
			}
			managed[k] = c
			continue
		}
		c, cerr := canonicalJSON(raw)
		if cerr != nil {
			return nil, nil, fmt.Errorf("override %q from Hindsight is not JSON: %v", k, cerr)
		}
		unmanaged[k] = c
	}
	return managed, unmanaged, nil
}

// sortedKeys is for deterministic messages.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
