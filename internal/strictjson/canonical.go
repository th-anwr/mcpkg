// Package strictjson canonicalizes JSON objects for digests: duplicate keys,
// trailing data and deep nesting are refused; number tokens are kept as is.
package strictjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// Canonical retains number tokens and sorts object keys using encoding/json.
// It is deliberately versioned and is not a claim of RFC 8785 compliance.
func Canonical(raw []byte, max int) ([]byte, error) {
	if len(raw) == 0 || len(raw) > max {
		return nil, errors.New("json: size")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	v, err := value(d, 0)
	if err != nil {
		return nil, err
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, errors.New("json: trailing data")
	}
	if _, ok := v.(map[string]any); !ok {
		return nil, errors.New("json: object required")
	}
	return json.Marshal(v)
}
func value(d *json.Decoder, depth int) (any, error) {
	if depth > 64 {
		return nil, errors.New("json: depth")
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := t.(json.Delim)
	if !ok {
		return t, nil
	}
	switch delim {
	case '{':
		obj := map[string]any{}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			key, ok := k.(string)
			if !ok {
				return nil, errors.New("json: key")
			}
			if _, exists := obj[key]; exists {
				return nil, errors.New("json: duplicate key")
			}
			v, err := value(d, depth+1)
			if err != nil {
				return nil, err
			}
			obj[key] = v
		}
		end, err := d.Token()
		if err != nil || end != json.Delim('}') {
			return nil, errors.New("json: object end")
		}
		return obj, nil
	case '[':
		a := []any{}
		for d.More() {
			v, err := value(d, depth+1)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		end, err := d.Token()
		if err != nil || end != json.Delim(']') {
			return nil, errors.New("json: array end")
		}
		return a, nil
	default:
		return nil, errors.New("json: delimiter")
	}
}
