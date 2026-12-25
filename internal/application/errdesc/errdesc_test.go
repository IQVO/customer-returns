package errdesc_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/IQVO/customer-returns/internal/application/errdesc"
	"github.com/IQVO/customer-returns/internal/domain/shared"
)

func TestDescribeDropsQuotedValues(t *testing.T) {
	const secret = "quoted-value"
	cases := map[string]error{
		"":                               nil,
		"postgres error, SQLSTATE 22P02": fmt.Errorf("query: %w", &pgconn.PgError{Code: "22P02", Message: secret}),
		shared.ErrValidation.Error():     fmt.Errorf("apply: %w: reason %q", shared.ErrValidation, secret),
		"dial tcp: refused":              errors.New("dial tcp:\n refused"),
	}
	for want, err := range cases {
		if got := errdesc.Describe(err); got != want {
			t.Errorf("Describe(%v) = %q, want %q", err, got, want)
		}
	}
}
