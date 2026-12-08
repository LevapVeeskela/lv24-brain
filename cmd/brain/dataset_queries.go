package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset/recipes"
)

// loadRetrievalQueries reads a --queries file in the eval/realqueries.json
// shape. An error names the file and, when it can be found, the line of the
// broken JSON or of the query that fails validation.
func loadRetrievalQueries(path string) ([]recipes.RetrievalQuery, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("--queries: %w", err)
	}
	queries, err := recipes.ParseRetrievalQueries(raw)
	if err == nil {
		return queries, nil
	}
	if line := queryErrorLine(raw, err); line > 0 {
		return nil, fmt.Errorf("--queries %s: line %d: %w", path, line, err)
	}
	return nil, fmt.Errorf("--queries %s: %w", path, err)
}

// queryErrorLine finds the line of a parse error: the offset of a JSON
// syntax or type error, else the first query that fails validation alone.
func queryErrorLine(raw []byte, err error) int {
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return lineAt(raw, syntax.Offset)
	}
	var typ *json.UnmarshalTypeError
	if errors.As(err, &typ) {
		return lineAt(raw, typ.Offset)
	}
	for _, q := range queryElements(raw) {
		doc := append(append([]byte(`{"version":1,"queries":[`), q.raw...), ']', '}')
		if _, err := recipes.ParseRetrievalQueries(doc); err != nil {
			return lineAt(raw, q.offset)
		}
	}
	return 0
}

type queryElement struct {
	raw    json.RawMessage
	offset int64
}

// queryElements returns the elements of the top-level "queries" array with
// the byte offset each starts at; nil when the document is not that shape.
func queryElements(raw []byte) []queryElement {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil
		}
		if key != "queries" {
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				return nil
			}
			continue
		}
		if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
			return nil
		}
		var out []queryElement
		for dec.More() {
			var elem json.RawMessage
			if dec.Decode(&elem) != nil {
				return out
			}
			out = append(out, queryElement{raw: elem, offset: dec.InputOffset() - int64(len(elem))})
		}
		return out
	}
	return nil
}

// lineAt is the 1-based line of a byte offset.
func lineAt(raw []byte, offset int64) int {
	if offset < 0 {
		offset = 0
	}
	if offset > int64(len(raw)) {
		offset = int64(len(raw))
	}
	return bytes.Count(raw[:offset], []byte{'\n'}) + 1
}
