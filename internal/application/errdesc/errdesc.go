// Package errdesc describes an error for a log line, a span or a dead-letter
// header without the values it quotes. Domain validation and PostgreSQL error
// texts repeat request and event content, which must not leave this service
// through telemetry (no PII anywhere).
package errdesc

import (
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/IQVO/customer-returns/internal/domain/shared"
)

// sqlStater is what a PostgreSQL driver error offers (pgconn.PgError), so this
// package needs no driver import.
type sqlStater interface{ SQLState() string }

var lineBreaks = strings.NewReplacer("\r", "", "\n", "")

// Describe returns a value-free text of err: the SQLSTATE of a PostgreSQL
// error, the class of a domain error, and otherwise the error text without line
// breaks and with every quoting cause (JSON, time and number parsing, request
// URL query and userinfo) described by its kind. "" for nil.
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
	return lineBreaks.Replace(unquoted(err))
}

// unquoted is err's text with the values its causes quote replaced.
func unquoted(err error) string {
	msg := err.Error()
	replace := func(cause error, desc string) {
		msg = strings.ReplaceAll(msg, cause.Error(), desc)
	}
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		replace(syntaxErr, "invalid JSON at offset "+strconv.FormatInt(syntaxErr.Offset, 10))
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		// Value is "string", "number 12.5", ...: keep the kind only.
		kind, _, _ := strings.Cut(typeErr.Value, " ")
		replace(typeErr, "JSON field "+strconv.Quote(typeErr.Field)+": cannot decode "+kind+" into "+typeErr.Type.String())
	}
	var timeErr *time.ParseError
	if errors.As(err, &timeErr) {
		replace(timeErr, "invalid timestamp")
	}
	var numErr *strconv.NumError
	if errors.As(err, &numErr) {
		replace(numErr, "invalid number: "+numErr.Err.Error())
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		msg = strings.ReplaceAll(msg, strconv.Quote(urlErr.URL), strconv.Quote(bareURL(urlErr.URL)))
	}
	return msg
}

// bareURL is raw without its query, fragment and userinfo.
func bareURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "redacted"
	}
	u.RawQuery, u.Fragment, u.User = "", "", nil
	return u.String()
}
