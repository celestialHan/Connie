package jsonx

import "encoding/json"

type Object map[string]any

func Str(o Object, k string) string { s, _ := o[k].(string); return s }
func Obj(o Object, k string) Object { v, _ := o[k].(Object); return v }
func Num(o Object, k string) int64  { n, _ := o[k].(json.Number).Int64(); return n }
func List(o Object, k string) []any { v, _ := o[k].([]any); return v }
func Has(o Object, k string) bool   { _, ok := o[k]; return ok }

type Rule func(value any) bool

func Shape(v any, required, optional map[string]Rule) bool {
	o, ok := v.(Object)
	if !ok {
		return false
	}
	for k := range required {
		if !Has(o, k) {
			return false
		}
	}
	for k, value := range o {
		r := required[k]
		if r == nil {
			r = optional[k]
		}
		if r == nil || !r(value) {
			return false
		}
	}
	return true
}

func Text(v any) bool { s, ok := v.(string); return ok && s != "" }

func Boolean(v any) bool { _, ok := v.(bool); return ok }

func Enum(options ...string) Rule {
	return func(v any) bool {
		for _, s := range options {
			if s == v {
				return true
			}
		}
		return false
	}
}

func Integer(min, max int64) Rule {
	return func(v any) bool {
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		i, err := n.Int64()
		return err == nil && i >= min && i <= max
	}
}

func Array(item Rule) Rule {
	return func(v any) bool {
		a, ok := v.([]any)
		if !ok {
			return false
		}
		for _, x := range a {
			if !item(x) {
				return false
			}
		}
		return true
	}
}
