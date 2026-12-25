// Package errdesc describes an error for a log line, a span or a dead-letter
// header without the values it quotes. Domain validation and PostgreSQL error
// texts repeat request and event content, which must not leave this service
// through telemetry (no PII anywhere).
package errdesc

import (
	"errors"
	"strings"

	"github.com/IQVO/customer-returns/internal/domain/shared"
)

// sqlStater is what a PostgreSQL driver error offers (pgconn.PgError), so this
// package needs no driver import.
type sqlStater interface{ SQLState() string }

var lineBreaks = strings.NewReplacer("\r", "", "\n", "")

// Describe returns a value-free text of err: the SQLSTATE of a PostgreSQL
// error, the class of a domain error, and otherwise (infrastructure errors,
// which quote no payload) the error text without line breaks. "" for nil.
func Describe(err error) string {
	if err == nil {
		return ""
	}
	var pg sqlStater
	if errors.As(err, &pg) {
		return "postgres error, SQLSTATE " + lineBreaks.Replace(pg.SQLState())
	}
	for _, class := range []error{shared.ErrValidation, shared.ErrInvalidSnapshot, shared.ErrIllegalTransition} {
		if errors.Is(err, class) {
			return class.Error()
		}
	}
	return lineBreaks.Replace(err.Error())
}
