package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// A small JSON Schema validator for tool arguments. Models mostly follow the
// schema they are given, but "mostly" isn't a check: arguments are validated
// here before anything is called. It covers what tool schemas use (types,
// required, enum, ranges, patterns, nesting, anyOf); keywords it doesn't know
// are ignored, as the specification asks.

type jsonSchema struct {
	Type       any                        `json:"type"`
	Properties map[string]json.RawMessage `json:"properties"`
	Required   []string                   `json:"required"`
	Additional json.RawMessage            `json:"additionalProperties"`
	Items      json.RawMessage            `json:"items"`
	Enum       []any                      `json:"enum"`
	Const      json.RawMessage            `json:"const"`
	Minimum    *float64                   `json:"minimum"`
	Maximum    *float64                   `json:"maximum"`
	MinLength  *int                       `json:"minLength"`
	MaxLength  *int                       `json:"maxLength"`
	MinItems   *int                       `json:"minItems"`
	MaxItems   *int                       `json:"maxItems"`
	Pattern    string                     `json:"pattern"`
	AnyOf      []json.RawMessage          `json:"anyOf"`
	OneOf      []json.RawMessage          `json:"oneOf"`
	AllOf      []json.RawMessage          `json:"allOf"`
}

func parseSchema(raw json.RawMessage) (*jsonSchema, error) {
	var s jsonSchema
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// checkSchema makes sure a tool's parameter schema describes an object and
// can be read all the way down.
func checkSchema(raw json.RawMessage) error {
	s, err := parseSchema(raw)
	if err != nil {
		return errors.New("it isn't a JSON object")
	}
	if s.Type != nil && s.Type != "object" {
		return errors.New(`the top level must have "type": "object"`)
	}
	return walkSchema(raw, 0)
}

func walkSchema(raw json.RawMessage, depth int) error {
	if depth > 20 {
		return errors.New("it is nested too deeply")
	}
	s, err := parseSchema(raw)
	if err != nil {
		if b := bytes.TrimSpace(raw); string(b) == "true" || string(b) == "false" {
			return nil
		}
		return err
	}
	if s.Pattern != "" {
		if _, err := regexp.Compile(s.Pattern); err != nil {
			return fmt.Errorf("the pattern %q isn't supported", s.Pattern)
		}
	}
	for name, p := range s.Properties {
		if err := walkSchema(p, depth+1); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for _, list := range [][]json.RawMessage{s.AnyOf, s.OneOf, s.AllOf} {
		for _, p := range list {
			if err := walkSchema(p, depth+1); err != nil {
				return err
			}
		}
	}
	if len(s.Items) > 0 && s.Items[0] == '{' {
		return walkSchema(s.Items, depth+1)
	}
	return nil
}

// validateArgs checks tool arguments against their schema. strict also
// refuses arguments the schema doesn't mention.
func validateArgs(schema, args json.RawMessage, strict bool) error {
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage("{}")
	}
	var v any
	if err := json.Unmarshal(args, &v); err != nil {
		return errors.New("the arguments aren't valid JSON")
	}
	if _, ok := v.(map[string]any); !ok {
		return errors.New("the arguments must be a JSON object")
	}
	if len(bytes.TrimSpace(schema)) == 0 {
		return nil
	}
	return validateValue(schema, v, "", strict, 0)
}

func validateValue(raw json.RawMessage, v any, at string, strict bool, depth int) error {
	if depth > 30 {
		return errors.New("the arguments are nested too deeply")
	}
	switch string(bytes.TrimSpace(raw)) {
	case "true", "":
		return nil
	case "false":
		return fmt.Errorf("%s isn't allowed", orDefault(at, "this value"))
	}
	s, err := parseSchema(raw)
	if err != nil {
		return nil // a schema we can't read doesn't block the call
	}
	name := orDefault(at, "the arguments")
	if s.Type != nil && !typeMatches(s.Type, v) {
		return fmt.Errorf("%s must be of type %v", name, s.Type)
	}
	if len(s.Enum) > 0 && !slices.ContainsFunc(s.Enum, func(e any) bool { return mustJSON(e) == mustJSON(v) }) {
		return fmt.Errorf("%s must be one of %s", name, mustJSON(s.Enum))
	}
	if len(s.Const) > 0 {
		var c any
		if json.Unmarshal(s.Const, &c) == nil && mustJSON(c) != mustJSON(v) {
			return fmt.Errorf("%s must be %s", name, s.Const)
		}
	}
	for _, p := range s.AllOf {
		if err := validateValue(p, v, at, false, depth+1); err != nil {
			return err
		}
	}
	for _, list := range [][]json.RawMessage{s.AnyOf, s.OneOf} {
		if len(list) == 0 {
			continue
		}
		var last error
		ok := false
		for _, p := range list {
			if last = validateValue(p, v, at, false, depth+1); last == nil {
				ok = true
				break
			}
		}
		if !ok {
			return last
		}
	}
	switch x := v.(type) {
	case map[string]any:
		for _, r := range s.Required {
			if _, ok := x[r]; !ok {
				return fmt.Errorf("%s is missing", join(at, r))
			}
		}
		for k, item := range x {
			if p, ok := s.Properties[k]; ok {
				if err := validateValue(p, item, join(at, k), strict, depth+1); err != nil {
					return err
				}
				continue
			}
			switch extra := string(bytes.TrimSpace(s.Additional)); {
			case extra == "false", extra == "" && strict && s.Properties != nil:
				return fmt.Errorf("%s isn't a parameter of this tool", join(at, k))
			case strings.HasPrefix(extra, "{"):
				if err := validateValue(s.Additional, item, join(at, k), strict, depth+1); err != nil {
					return err
				}
			}
		}
	case []any:
		if s.MinItems != nil && len(x) < *s.MinItems || s.MaxItems != nil && len(x) > *s.MaxItems {
			return fmt.Errorf("%s has the wrong number of items", name)
		}
		if len(s.Items) > 0 && s.Items[0] == '{' {
			for i, item := range x {
				if err := validateValue(s.Items, item, fmt.Sprintf("%s[%d]", at, i), strict, depth+1); err != nil {
					return err
				}
			}
		}
	case string:
		n := utf8.RuneCountInString(x)
		if s.MinLength != nil && n < *s.MinLength || s.MaxLength != nil && n > *s.MaxLength {
			return fmt.Errorf("%s has the wrong length", name)
		}
		if s.Pattern != "" {
			if re, err := regexp.Compile(s.Pattern); err == nil && !re.MatchString(x) {
				return fmt.Errorf("%s doesn't match the expected format", name)
			}
		}
	case float64:
		if s.Minimum != nil && x < *s.Minimum || s.Maximum != nil && x > *s.Maximum {
			return fmt.Errorf("%s is out of range", name)
		}
	}
	return nil
}

func join(at, k string) string {
	if at == "" {
		return k
	}
	return at + "." + k
}

func typeMatches(t any, v any) bool {
	if list, ok := t.([]any); ok {
		return slices.ContainsFunc(list, func(x any) bool { return typeMatches(x, v) })
	}
	switch t {
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "number":
		_, ok := v.(float64)
		return ok
	case "integer":
		f, ok := v.(float64)
		return ok && f == math.Trunc(f)
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "null":
		return v == nil
	}
	return true
}
