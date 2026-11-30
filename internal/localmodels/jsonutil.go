package localmodels

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// decodeObject parses a JSON object keeping numbers as written.
func decodeObject(b []byte) (map[string]any, error) {
	if len(bytes.TrimSpace(b)) == 0 {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, fmt.Errorf("not a JSON object")
	}
	return m, nil
}

// encodeIndented is the form aiman writes files in.
func encodeIndented(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// canonical is v as JSON with sorted keys and no whitespace.
func canonical(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// plain round-trips v through JSON so it compares and hashes like a value
// read from a file. Numbers become float64, as encoding/json reads them;
// canonical writes a float64 and a json.Number of the same integer alike.
func plain(v any) any {
	var out any
	_ = json.Unmarshal(canonical(v), &out)
	return out
}
