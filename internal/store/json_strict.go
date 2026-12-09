package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"unicode/utf8"
)

// jsonFieldError names only fields and array indices defined by the store schema.
type jsonFieldError struct {
	path    string
	problem string
	cause   error
}

func (e *jsonFieldError) Error() string { return e.path + ": " + e.problem }
func (e *jsonFieldError) Unwrap() error { return e.cause }

func validateJSONLexically(data []byte) error {
	if !utf8.Valid(data) {
		return errors.New("JSON contains invalid UTF-8")
	}
	if !json.Valid(data) {
		var ignored json.RawMessage
		// Keep the standard syntax error for programmatic inspection.
		return json.Unmarshal(data, &ignored)
	}
	if err := validateJSONSurrogates(data); err != nil {
		return err
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := walkJSONValue(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("the file must contain a single JSON value")
	}
	return nil
}

// validateJSONSurrogates runs after the standard grammar check but before any
// string decoding. encoding/json would otherwise replace unpaired surrogates.
func validateJSONSurrogates(data []byte) error {
	inString := false
	for i := 0; i < len(data); i++ {
		if data[i] == '"' {
			inString = !inString
			continue
		}
		if !inString || data[i] != '\\' {
			continue
		}

		i++
		if data[i] != 'u' {
			continue
		}
		value, _ := strconv.ParseUint(string(data[i+1:i+5]), 16, 16)
		i += 4

		switch {
		case value >= 0xdc00 && value <= 0xdfff:
			return errors.New("JSON contains an unpaired low surrogate")
		case value >= 0xd800 && value <= 0xdbff:
			if i+6 >= len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
				return errors.New("JSON contains an unpaired high surrogate")
			}
			next, _ := strconv.ParseUint(string(data[i+3:i+7]), 16, 16)
			if next < 0xdc00 || next > 0xdfff {
				return errors.New("JSON contains an unpaired high surrogate")
			}
			i += 6
		}
	}
	return nil
}

func walkJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}

	switch delim {
	case '{':
		names := make(map[string]struct{})
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := token.(string)
			if !ok {
				return errors.New("expected a JSON object key")
			}
			if _, exists := names[name]; exists {
				return errors.New("duplicate JSON object key")
			}
			names[name] = struct{}{}
			if err := walkJSONValue(decoder); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := walkJSONValue(decoder); err != nil {
				return err
			}
		}
	default:
		return errors.New("expected a JSON value")
	}

	// The standard decoder checks that the closing delimiter matches.
	_, err = decoder.Token()
	return err
}

func readJSONObject(data []byte, path string) (map[string]json.RawMessage, error) {
	if len(data) == 0 || data[0] != '{' {
		return nil, &jsonFieldError{path: path, problem: "expected an object"}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, &jsonFieldError{path: path, problem: "invalid object", cause: err}
	}
	return fields, nil
}

// validateDTOValue compares the JSON shape to the private v1 DTOs only. Their
// field names are exact wire keys. A pointer denotes a nullable field, and
// nested history lists may be null while the three top-level lists are required.
func validateDTOValue(data []byte, typ reflect.Type, path string, nullable bool) error {
	if bytes.Equal(data, []byte("null")) {
		if nullable {
			return nil
		}
		return &jsonFieldError{path: path, problem: "null is not allowed"}
	}
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}

	switch typ.Kind() {
	case reflect.Struct:
		fields, err := readJSONObject(data, path)
		if err != nil {
			return err
		}
		return validateDTOObject(fields, typ, path)
	case reflect.Slice:
		if len(data) == 0 || data[0] != '[' {
			return &jsonFieldError{path: path, problem: "expected an array"}
		}
		var values []json.RawMessage
		if err := json.Unmarshal(data, &values); err != nil {
			return &jsonFieldError{path: path, problem: "invalid array", cause: err}
		}
		for index, value := range values {
			if err := validateDTOValue(value, typ.Elem(), arrayFieldPath(path, index), false); err != nil {
				return err
			}
		}
	case reflect.String:
		if len(data) == 0 || data[0] != '"' {
			return &jsonFieldError{path: path, problem: "expected a string"}
		}
	case reflect.Int64, reflect.Uint32, reflect.Uint64:
		return validateDTOInteger(data, typ, path)
	default:
		return &jsonFieldError{path: path, problem: "unsupported schema field type"}
	}

	return nil
}

func validateDTOObject(fields map[string]json.RawMessage, typ reflect.Type, path string) error {
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		fieldPath := path + "." + field.Name
		value, found := fields[field.Name]
		if !found {
			return &jsonFieldError{path: fieldPath, problem: "required key is missing"}
		}
		nullable := field.Type.Kind() == reflect.Pointer ||
			(field.Type.Kind() == reflect.Slice && typ != reflect.TypeFor[snapshotDTO]())
		if err := validateDTOValue(value, field.Type, fieldPath, nullable); err != nil {
			return err
		}
	}
	if len(fields) != typ.NumField() {
		return &jsonFieldError{path: path, problem: "contains an unknown key"}
	}
	return nil
}

func validateDTOInteger(data []byte, typ reflect.Type, path string) error {
	if len(data) == 0 ||
		((data[0] < '0' || data[0] > '9') && (data[0] != '-' || typ.Kind() != reflect.Int64)) {
		return &jsonFieldError{path: path, problem: "expected a decimal integer"}
	}
	var err error
	if typ.Kind() == reflect.Int64 {
		_, err = strconv.ParseInt(string(data), 10, typ.Bits())
	} else {
		_, err = strconv.ParseUint(string(data), 10, typ.Bits())
	}
	if err != nil {
		return &jsonFieldError{path: path, problem: "invalid decimal integer or out of range", cause: err}
	}
	return nil
}

// Check text before marshaling so a lossy UTF-8 replacement cannot enter the
// checksum and become indistinguishable from an intentional replacement rune.
func validateDTOText(value reflect.Value, path string) error {
	switch value.Kind() {
	case reflect.String:
		if !utf8.ValidString(value.String()) {
			return &jsonFieldError{path: path, problem: "invalid UTF-8"}
		}
	case reflect.Pointer:
		if !value.IsNil() {
			return validateDTOText(value.Elem(), path)
		}
	case reflect.Struct:
		for i := 0; i < value.NumField(); i++ {
			if err := validateDTOText(value.Field(i), path+"."+value.Type().Field(i).Name); err != nil {
				return err
			}
		}
	case reflect.Slice:
		for i := 0; i < value.Len(); i++ {
			if err := validateDTOText(value.Index(i), arrayFieldPath(path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func arrayFieldPath(path string, index int) string {
	return fmt.Sprintf("%s[%d]", path, index)
}
