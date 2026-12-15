package dsm

import (
	"encoding/json"
	"strconv"
	"strings"
)

// obj wraps a decoded JSON object. DSM's field types vary between versions
// (numbers sent as strings, objects instead of numbers), so reads are tolerant.
type obj map[string]any

func decodeObj(data json.RawMessage) (obj, error) {
	var o obj
	if err := json.Unmarshal(data, &o); err != nil {
		return nil, err
	}
	return o, nil
}

func (o obj) sub(key string) obj {
	if m, ok := o[key].(map[string]any); ok {
		return obj(m)
	}
	return obj{}
}

func (o obj) list(key string) []obj {
	arr, _ := o[key].([]any)
	out := make([]obj, 0, len(arr))
	for _, v := range arr {
		if m, ok := v.(map[string]any); ok {
			out = append(out, obj(m))
		}
	}
	return out
}

func (o obj) strings(key string) []string {
	arr, _ := o[key].([]any)
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		if s := toStr(v); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// str returns the first non-empty value among keys, as a string.
func (o obj) str(keys ...string) string {
	for _, k := range keys {
		if s := toStr(o[k]); s != "" {
			return s
		}
	}
	return ""
}

// num returns the first numeric value among keys; ok is false if none.
func (o obj) num(keys ...string) (float64, bool) {
	for _, k := range keys {
		if v, ok := toNum(o[k]); ok {
			return v, true
		}
	}
	return 0, false
}

// numOr returns num(keys...) or def.
func (o obj) numOr(def float64, keys ...string) float64 {
	if v, ok := o.num(keys...); ok {
		return v
	}
	return def
}

func (o obj) boolean(keys ...string) bool {
	for _, k := range keys {
		switch v := o[k].(type) {
		case bool:
			return v
		case string:
			if b, err := strconv.ParseBool(v); err == nil {
				return b
			}
			if v == "yes" || v == "on" {
				return true
			}
		case float64:
			return v != 0
		}
	}
	return false
}

func toStr(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	}
	return ""
}

func toNum(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f, err == nil
	case map[string]any: // e.g. remain_life: {"value": 98, "trustable": true}
		return toNum(t["value"])
	}
	return 0, false
}
