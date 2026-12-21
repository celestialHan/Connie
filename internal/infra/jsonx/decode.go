// Package jsonx decodes bounded JSON values and validates object fields.
package jsonx

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"unicode/utf8"
)

var errJSON = errors.New("invalid JSON")

// encoding/json replaces unpaired surrogates. Check string escapes before
// tokenization, while preserving valid pairs and literal replacement characters.
func validScalars(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	inString := false
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == '"':
			inString = !inString
		case inString && b[i] == '\\':
			i++
			if i >= len(b) {
				return false
			}
			if b[i] != 'u' {
				continue
			}
			code := func(start int) uint64 {
				if start+4 > len(b) {
					return 0
				}
				n, _ := strconv.ParseUint(string(b[start:start+4]), 16, 16)
				return n
			}
			n := code(i + 1)
			i += 4
			if n >= 0xdc00 && n <= 0xdfff {
				return false
			}
			if n >= 0xd800 && n <= 0xdbff {
				if i+6 >= len(b) || b[i+1] != '\\' || b[i+2] != 'u' {
					return false
				}
				m := code(i + 3)
				if m < 0xdc00 || m > 0xdfff {
					return false
				}
				i += 6
			}
		}
	}
	return true
}

// Decode rejects invalid Unicode, duplicate keys, nesting beyond 16 levels
// and trailing input. A nil validNumber accepts every JSON number as json.Number.
func Decode(b []byte, validNumber func(number json.Number) bool) (any, error) {
	if !validScalars(b) {
		return nil, errJSON
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	v, err := tokenValue(d, 0, validNumber)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errJSON
	}
	return v, nil
}

func tokenValue(d *json.Decoder, depth int, validNumber func(number json.Number) bool) (any, error) {
	if depth > 16 {
		return nil, errJSON
	}
	t, err := d.Token()
	if err != nil {
		return nil, errJSON
	}
	switch t {
	case json.Delim('{'):
		o := Object{}
		for d.More() {
			key, err := d.Token()
			k, ok := key.(string)
			if err != nil || !ok || Has(o, k) {
				return nil, errJSON
			}
			v, err := tokenValue(d, depth+1, validNumber)
			if err != nil {
				return nil, err
			}
			o[k] = v
		}
		end, err := d.Token()
		if err != nil || end != json.Delim('}') {
			return nil, errJSON
		}
		return o, nil
	case json.Delim('['):
		a := []any{}
		for d.More() {
			v, err := tokenValue(d, depth+1, validNumber)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		end, err := d.Token()
		if err != nil || end != json.Delim(']') {
			return nil, errJSON
		}
		return a, nil
	}
	if n, ok := t.(json.Number); ok && validNumber != nil && !validNumber(n) {
		return nil, errJSON
	}
	return t, nil
}
