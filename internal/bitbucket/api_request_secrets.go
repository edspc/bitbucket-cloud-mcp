package bitbucket

import (
	"bytes"
	"encoding/json"
	"errors"
)

func prepareAPIRequestBody(body []byte, values map[string]string) ([]byte, error) {
	var template any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&template); err != nil {
		return nil, errors.New("body must be valid JSON")
	}
	used := make(map[string]bool, len(values))
	remaining := maxAPIRequestBytes
	resolved, err := resolveAPIRequestSecrets(template, values, used, &remaining)
	if err != nil {
		return nil, err
	}
	if len(used) != len(values) {
		return nil, errors.New("each declared secret must have a placeholder in the API body")
	}
	if len(values) == 0 {
		return body, nil
	}
	return json.Marshal(resolved)
}

func resolveAPIRequestSecrets(node any, values map[string]string, used map[string]bool, remaining *int) (any, error) {
	switch obj := node.(type) {
	case map[string]any:
		if raw, marker := obj["$secret"]; marker {
			name, ok := raw.(string)
			if len(obj) != 1 || !ok {
				return nil, errors.New("an API secret placeholder must be an object with only a string $secret field")
			}
			value, declared := values[name]
			if !declared {
				return nil, errors.New("the API body uses an undeclared secret placeholder")
			}
			*remaining -= len(value)
			if *remaining < 0 {
				return nil, errors.New("API request with expanded secrets must be at most 64 KiB")
			}
			used[name] = true
			return value, nil
		}
		for key, child := range obj {
			if sensitiveAPIField(key) || key == "value" && obj["secured"] == true && child != nil {
				slot, _ := child.(map[string]any)
				if _, marker := slot["$secret"]; !marker {
					return nil, errors.New("secrets must not be supplied as tool arguments; use a declared $secret placeholder")
				}
			}
			value, err := resolveAPIRequestSecrets(child, values, used, remaining)
			if err != nil {
				return nil, err
			}
			obj[key] = value
		}
	case []any:
		for i, child := range obj {
			value, err := resolveAPIRequestSecrets(child, values, used, remaining)
			if err != nil {
				return nil, err
			}
			obj[i] = value
		}
	}
	return node, nil
}
