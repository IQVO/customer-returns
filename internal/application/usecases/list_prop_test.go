package usecases_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/customer-returns/internal/adapters/outbound/memory"
	"github.com/IQVO/customer-returns/internal/application/requests"
	"github.com/IQVO/customer-returns/internal/application/usecases"
	"github.com/IQVO/customer-returns/internal/domain/returnauthorization"
)

// listSave stores one authorization of orderID authorized at at, and returns its cursor key "<instant>|<id>".
func listSave(rt *rapid.T, repo *memory.AuthorizationRepository, orderID, id string, at time.Time) string {
	a, err := returnauthorization.Authorize(returnauthorization.NewAuthorization{
		ID: returnauthorization.ID(id), OrderID: orderID, GroupNo: 1, Reason: returnauthorization.ReasonOther,
		Lines:       []returnauthorization.Line{{LineNo: 1, CatalogItemID: "sku-1", Quantity: 1}},
		Disposition: returnauthorization.NearestReturnsCenter, DestinationNodeID: "node-rc-1", AuthorizedAt: at,
	}, at)
	if err != nil {
		rt.Fatalf("Authorize: %v", err)
	}
	if err := repo.Save(context.Background(), a); err != nil {
		rt.Fatalf("Save: %v", err)
	}
	return fmt.Sprintf("%s|%s", at.Format(time.RFC3339Nano), id)
}

// listCursorRequest decodes a nextCursor the way the REST adapter does.
func listCursorRequest(rt *rapid.T, limit int, cursor string) requests.ListAuthorizations {
	req := requests.ListAuthorizations{OrderID: "ord-1", Limit: limit}
	if cursor == "" {
		return req
	}
	parts := strings.SplitN(cursor, "|", 2)
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil || len(parts) != 2 {
		rt.Fatalf("the cursor %q does not decode", cursor)
	}
	req.AfterCreatedAt, req.AfterID = at, returnauthorization.ID(parts[1])
	return req
}

// listWalk pages through ord-1 with the given limit, checking each page, and returns the keys in the order served.
func listWalk(rt *rapid.T, svc *usecases.Service, limit, size, n int) []string {
	var got []string
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > n+1 {
			rt.Fatalf("paging does not terminate after %d pages for %d items", pages, n)
		}
		page, err := svc.ListReturnAuthorizations(context.Background(), listCursorRequest(rt, limit, cursor))
		if err != nil {
			rt.Fatalf("page %d: %v", pages, err)
		}
		if page.Items == nil || len(page.Items) > size {
			rt.Fatalf("page %d has %d items (nil=%v), limit %d", pages, len(page.Items), page.Items == nil, size)
		}
		for _, it := range page.Items {
			got = append(got, fmt.Sprintf("%s|%s", it.AuthorizedAt.UTC().Format(time.RFC3339Nano), it.AuthorizationID))
		}
		if page.NextCursor == "" {
			return got
		}
		if len(page.Items) != size {
			rt.Fatalf("page %d announces more but holds %d of %d", pages, len(page.Items), size)
		}
		cursor = page.NextCursor
	}
}

// TestListReturnAuthorizationsPagesProp: walking the keyset pages of an order, feeding each nextCursor back as the
// REST adapter decodes it, yields every authorization of THAT order exactly once, newest first (ties by id,
// descending), every page within the clamped limit and full unless it is the last, and a cursor only when more
// follow, including when the count is an exact multiple of the page size.
func TestListReturnAuthorizationsPagesProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		repo := memory.NewAuthorizationRepository(memory.NewStore())
		svc := usecases.New(usecases.Deps{Authorizations: repo}, usecases.Config{})
		n := rapid.IntRange(0, 45).Draw(rt, "n")
		var want []string
		for i := 0; i < n; i++ {
			order := rapid.SampledFrom([]string{"ord-1", "ord-1", "ord-2"}).Draw(rt, "order")
			// few distinct instants: many ties, so the id tie-break is what keeps the pages disjoint
			at := t0.Add(time.Duration(rapid.IntRange(0, 4).Draw(rt, "minute")) * time.Minute)
			key := listSave(rt, repo, order, fmt.Sprintf("ret-%03d", i), at)
			if order == "ord-1" {
				want = append(want, key)
			}
		}
		slices.SortFunc(want, func(a, b string) int { return strings.Compare(b, a) }) // newest first, ties by id descending

		limit := rapid.SampledFrom([]int{0, 1, 2, 3, 5, 7, 20, 100, 250}).Draw(rt, "limit")
		size := limit
		if size <= 0 {
			size = usecases.DefaultListLimit
		}
		size = min(size, usecases.MaxListLimit)

		got := listWalk(rt, svc, limit, size, n)
		if !slices.Equal(got, want) {
			rt.Fatalf("pages gave %v\nwant       %v", got, want)
		}
	})
}

// TestListReturnAuthorizationsClampProp: a page never holds more than MaxListLimit items, whatever limit the caller
// asks for, and a longer list is announced by a cursor.
func TestListReturnAuthorizationsClampProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		repo := memory.NewAuthorizationRepository(memory.NewStore())
		svc := usecases.New(usecases.Deps{Authorizations: repo}, usecases.Config{})
		n := rapid.IntRange(usecases.MaxListLimit+1, usecases.MaxListLimit+25).Draw(rt, "n")
		for i := 0; i < n; i++ {
			listSave(rt, repo, "ord-1", fmt.Sprintf("ret-%03d", i), t0.Add(time.Duration(i)*time.Second))
		}
		limit := rapid.SampledFrom([]int{usecases.MaxListLimit + 1, 250, 100000}).Draw(rt, "limit")
		page, err := svc.ListReturnAuthorizations(context.Background(), requests.ListAuthorizations{OrderID: "ord-1", Limit: limit})
		if err != nil || len(page.Items) != usecases.MaxListLimit || page.NextCursor == "" {
			rt.Fatalf("limit %d over %d items: %d items, cursor %q, %v", limit, n, len(page.Items), page.NextCursor, err)
		}
	})
}
