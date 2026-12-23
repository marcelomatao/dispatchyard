package plugins

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// decodeStrict decodes b into v and refuses a key v does not have, and a
// key that matches one only without regard to case, which encoding/json
// would otherwise accept.
func decodeStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return fmt.Errorf("more than one JSON value")
	}
	var given, known any
	back, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &given); err != nil {
		return err
	}
	if err := json.Unmarshal(back, &known); err != nil {
		return err
	}
	return sameKeys("", given, known)
}

// sameKeys checks that every key in given is spelled as in known.
func sameKeys(at string, given, known any) error {
	switch g := given.(type) {
	case map[string]any:
		k, _ := known.(map[string]any)
		for key, val := range g {
			kv, ok := k[key]
			if !ok {
				return fmt.Errorf("unknown key %q%s", key, at)
			}
			if err := sameKeys(fmt.Sprintf(" in %q", key), val, kv); err != nil {
				return err
			}
		}
	case []any:
		k, _ := known.([]any)
		for i, val := range g {
			if i < len(k) {
				if err := sameKeys(at, val, k[i]); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
