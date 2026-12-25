package kafka

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// decodeFailure says why data does not decode into dst without quoting it. The
// SDK's DataAs error embeds the whole payload and encoding/json and time errors
// quote values, so none of those texts may be wrapped: it reports the field,
// the expected type and the offset only.
func decodeFailure(data []byte, dst any) error {
	err := json.Unmarshal(data, dst)
	var (
		typeErr   *json.UnmarshalTypeError
		syntaxErr *json.SyntaxError
		timeErr   *time.ParseError
	)
	switch {
	case errors.As(err, &typeErr):
		return fmt.Errorf("data field %q is not a %s (offset %d)", typeErr.Field, typeErr.Type, typeErr.Offset)
	case errors.As(err, &syntaxErr):
		return fmt.Errorf("data is not valid JSON (offset %d)", syntaxErr.Offset)
	case errors.As(err, &timeErr):
		return errors.New("data carries an invalid timestamp")
	default:
		return errors.New("data does not match the expected shape")
	}
}
