package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// maxRequestBodySize bounds every request body. A rule's spec, a note or a
// list of transaction references fits well under it.
const maxRequestBodySize = 1 << 20 // 1 MiB

// decodeBody decodes a JSON request body into v; an absent body reads as an
// empty object, and what the operation requires says so. A field v does not
// have is refused, so a misspelled or retired field fails instead of being
// dropped, and so is anything after the JSON value.
func decodeBody(r *http.Request, v any) error {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxRequestBodySize))
	if err != nil {
		return fmt.Errorf("read the request body: %w", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("unexpected data after the JSON body")
	}
	return nil
}
