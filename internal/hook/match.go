package hook

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Match says whether a delivery fits every FIELD=VALUE. The reason is safe
// to show even if the request came from the internet.
func Match(only []string, header map[string]string, body []byte) (bool, string) {
	var data map[string]any
	for _, rule := range only {
		field, want, ok := strings.Cut(rule, "=")
		if !ok || field == "" {
			return false, "invalid filter"
		}
		var got string
		if key, headerField := strings.CutPrefix(strings.ToLower(field), "header."); headerField {
			got, ok = header[key]
			if !ok {
				for k, v := range header {
					if strings.EqualFold(k, key) {
						got, ok = v, true
						break
					}
				}
			}
			if !ok {
				return false, "missing header"
			}
		} else {
			if data == nil {
				dec := json.NewDecoder(bytes.NewReader(body))
				dec.UseNumber()
				if !json.Valid(body) || dec.Decode(&data) != nil || data == nil {
					return false, "expected a JSON object"
				}
			}
			var value any = data
			for key := range strings.SplitSeq(field, ".") {
				object, _ := value.(map[string]any)
				value, ok = object[key]
				if !ok {
					return false, "missing JSON field"
				}
			}
			switch v := value.(type) {
			case string:
				got = v
			case json.Number:
				got = v.String()
			case bool:
				if v {
					got = "true"
				} else {
					got = "false"
				}
			case nil:
				got = "null"
			default:
				return false, "expected a single JSON value"
			}
		}
		if !matches(want, got) {
			return false, "did not match --only"
		}
	}
	return true, ""
}

func matches(pattern, value string) bool {
	first, rest, star := strings.Cut(pattern, "*")
	if !star {
		return value == first
	}
	value, ok := strings.CutPrefix(value, first)
	if !ok {
		return false
	}
	for {
		part, next, star := strings.Cut(rest, "*")
		if !star {
			return strings.HasSuffix(value, part)
		}
		_, value, ok = strings.Cut(value, part)
		if !ok {
			return false
		}
		rest = next
	}
}
