//go:build integration

package buyer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/google/uuid"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/acquirer/mock"
	"github.com/Dentsun/shop3/internal/api"
	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
	"github.com/Dentsun/shop3/internal/mcp"
	"github.com/Dentsun/shop3/internal/nftsale"
	"github.com/Dentsun/shop3/internal/nftsale/chaintest"
	"github.com/Dentsun/shop3/internal/orders"
	"github.com/Dentsun/shop3/internal/x402"
)

const (
	merchantID = "SHOP30000000001"
	acqKey     = "buyer-test-acquirer-key-not-a-secret-0000" //nolint:gosec // throwaway test value
)

// liveShop is the shop wired as main does, with the mock acquirer and a fake chain, on a real test server, so the
// buyer's wire formats are checked against the shop's real handlers.
func liveShop(t *testing.T) *Client {
	t.Helper()
	ctx := context.Background()
	pool := dbtest.New(t)
	store := catalog.NewStore(pool)
	products, err := catalog.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Seed(ctx, products); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(nil)
	publicURL := "http://" + srv.Listener.Addr().String()

	clk := clock.System{}
	mockHandler := mock.New(pool, clk, mock.Config{MerchantID: merchantID, APIKey: acqKey})
	acq := acquirer.NewHTTP("mock", "http://mock.invalid", acqKey, &http.Client{Transport: acquirer.InProcess(mockHandler)})
	sessions := checkout.NewService(clk, merchantID, "mock")
	payments := orders.NewService(pool, clk, sessions, acq, orders.Config{PublicURL: publicURL, ShipDelay: time.Hour, FingerprintSecret: acqKey})
	terms := x402.Terms{ChainID: 31337, Asset: common.HexToAddress(assetAddr), PayTo: common.HexToAddress(shopAddr), Name: "USDC", Version: "2"}
	sales := nftsale.NewService(pool, clk, chaintest.New(), store, nftsale.Config{PublicURL: publicURL, PayTo: terms.PayTo})
	srv.Config.Handler = api.NewRouter(pool, store, api.NewCheckout(sessions, payments, pool, nil), api.NewOrders(payments, pool, ""), mockHandler,
		api.NewMerchant(api.MerchantInfo{
			Name: "Shop3", MerchantID: merchantID, MCC: "5651", PaymentProvider: "mock", PublicURL: publicURL,
			X402: &api.X402Info{Network: terms.Network(), Asset: terms.Asset.Hex(), PayTo: terms.PayTo.Hex(), DeliverTo: true},
		}),
		mcp.NewHandler(mcp.Shop{Catalog: store, Sessions: sessions, Orders: payments, Pool: pool, PublicURL: publicURL}),
		api.NewNFTs(store, x402.Verifier{Terms: terms, Clock: clk}, sales, publicURL))
	srv.Start()
	t.Cleanup(srv.Close)

	c, err := Connect(ctx, publicURL)
	if err != nil {
		t.Fatal(err)
	}
	c.AcquirerKey = acqKey
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestBuyer_PaysGoodsAgainstTheRealShop(t *testing.T) {
	c, ctx := liveShop(t), context.Background()
	if n, err := c.ToolCount(ctx); err != nil || n != 6 {
		t.Fatalf("%d tools: %v", n, err)
	}
	max := int64(3500)
	tees, err := c.Search(ctx, SearchArgs{Query: "tee", Kind: "goods", MaxPriceMinor: &max})
	if err != nil || len(tees) == 0 {
		t.Fatalf("%d tees: %v", len(tees), err)
	}
	s, err := c.CreateCheckout(ctx, uuid.NewString(), Item{ProductID: tees[0].ID, Quantity: 2})
	if err != nil || s.Status != "not_ready_for_payment" {
		t.Fatalf("a goods session without an address: %+v %v", s, err)
	}
	if s, err = c.ShipTo(ctx, s.ID, uuid.NewString(), SampleAddress); err != nil || s.Status != "ready_for_payment" {
		t.Fatalf("after the address: %+v %v", s, err)
	}
	total, err := s.Total()
	if err != nil || total != 2**tees[0].PriceMinor {
		t.Fatalf("total %d, %v", total, err)
	}

	declinedToken, err := c.Tokenize(ctx, s, "4000000000000010")
	if err != nil {
		t.Fatal(err)
	}
	declined, err := c.Complete(ctx, s.ID, declinedToken, uuid.NewString())
	if err != nil || declined.Order != nil || declined.PaymentResult.ResponseCode != "51" || declined.Status != "ready_for_payment" {
		t.Fatalf("declined: %+v %v", declined, err)
	}

	token, err := c.Tokenize(ctx, s, "4000000000000002")
	if err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	first, err := c.Complete(ctx, s.ID, token, key)
	if err != nil || first.Order == nil || !first.PaymentResult.Approved || first.Status != "completed" {
		t.Fatalf("approved: %+v %v", first, err)
	}
	again, err := c.Complete(ctx, s.ID, token, key)
	if err != nil || again.Order == nil || again.Order.ID != first.Order.ID || !again.Replayed {
		t.Fatalf("repeat: %+v %v", again, err)
	}
}

func TestBuyer_BuysAnNFTAgainstTheRealShop(t *testing.T) {
	c, ctx := liveShop(t), context.Background()
	cats, err := c.Search(ctx, SearchArgs{Query: "cat", Kind: "nft"})
	if err != nil || len(cats) < 2 {
		t.Fatalf("%d cats: %v", len(cats), err)
	}
	// The same payment for a differently priced NFT fails the value check (402), so the 409 needs an equal price.
	i := slices.IndexFunc(cats[1:], func(p Product) bool { return *p.PriceBase == *cats[0].PriceBase }) + 1
	if i == 0 {
		t.Fatal("no second NFT at the first one's price")
	}
	offer, err := c.Quote(ctx, cats[0])
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWallet("")
	if err != nil {
		t.Fatal(err)
	}
	payment, err := w.Sign(offer, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	reply, err := c.Purchase(ctx, cats[0].ID, "", payment)
	if err != nil {
		t.Fatal(err)
	}
	r, err := reply.Receipt()
	if err != nil || !strings.EqualFold(r.DeliverTo, w.Address().Hex()) {
		t.Fatalf("%+v %v", r, err)
	}
	again, err := c.Purchase(ctx, cats[0].ID, "", payment)
	if err != nil || again.Status != http.StatusOK || string(again.Body) != string(reply.Body) {
		t.Fatalf("repeat: %+v %v", again, err)
	}
	if other, err := c.Purchase(ctx, cats[i].ID, "", payment); err != nil || other.Status != http.StatusConflict {
		t.Fatalf("another product: %+v %v", other, err)
	}
}
