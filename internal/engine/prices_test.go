package engine

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/tickets"
)

func TestRefreshPricesKeepsTheLastGoodList(t *testing.T) {
	store, err := tickets.Open(filepath.Join(t.TempDir(), "tickets.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	body, requests := "not prices", 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" {
			t.Errorf("request carries %q", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	engine := New(Options{Store: store, PriceURL: server.URL})

	if err := engine.RefreshPrices(t.Context()); err == nil {
		t.Fatal("accepted a file that is not prices")
	}
	if at, _ := store.PricesFetchedAt(t.Context()); !at.IsZero() {
		t.Fatal("kept a bad list")
	}
	provider := `{"models":{"m":{"cost":{"input":1,"output":2}}}}`
	body = "{" + strings.Join([]string{`"openai":` + provider, `"google":` + provider, `"anthropic":` + provider, `"xai":` + provider}, ",") + "}"
	for range 2 {
		if err := engine.RefreshPrices(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if requests != 2 {
		t.Fatalf("requests = %d, want the second refresh of a fresh list to ask nothing", requests)
	}
}
