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

// errEmptyBody is a missing request body where one is required.
var errEmptyBody = errors.New("the request body is empty")

// decodeStrict decodes a JSON request body into v. A field v does not have
// is refused, so a misspelled or retired field fails instead of being
// dropped, and so is anything after the JSON value.
func decodeStrict(r *http.Request, v any) error {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxRequestBodySize))
	if err != nil {
		return fmt.Errorf("read the request body: %w", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return errEmptyBody
	}
	return decodeStrictBytes(body, v)
}

// decodeOptionalBody is decodeStrict for an endpoint whose body may be absent.
func decodeOptionalBody(r *http.Request, v any) error {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxRequestBodySize))
	if err != nil {
		return fmt.Errorf("read the request body: %w", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	return decodeStrictBytes(body, v)
}

func decodeStrictBytes(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("unexpected data after the JSON body")
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("unexpected data after the JSON body")
	}
	return nil
}
