// Command buyer is the shop's sample buyer. It browses over MCP, buys one tee with a test card and one NFT with a
// test wallet, and prints each step. `make demo` runs it against the local stack.
//
//	go run ./examples/buyer -shop http://127.0.0.1:8082 -faucet-rpc http://127.0.0.1:8547
//
// The wallet key comes from BUYER_WALLET_KEY (64 hex digits); without it a fresh wallet is made for the run.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"

	"github.com/Dentsun/shop3/examples/buyer/buyer"
)

const (
	approvedCard = "4000000000000002"
	fundedUSDC   = 5_000_000 // five USDC, in base units
)

func main() {
	shop := flag.String("shop", "http://127.0.0.1:8082", "the shop's base URL")
	faucet := flag.String("faucet-rpc", "", "a development chain's RPC URL: mint the wallet test USDC through its unlocked first account (Anvil with MockUSDC only)")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := run(ctx, *shop, *faucet); err != nil {
		fmt.Fprintln(os.Stderr, "demo failed:", err)
		cancel()
		os.Exit(1) //nolint:gocritic // the deferred cancel has just run
	}
}

func run(ctx context.Context, shopURL, faucetRPC string) error {
	c, err := buyer.Connect(ctx, shopURL)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()

	fmt.Println("== Browse over MCP")
	maxTee := int64(3500)
	tees, err := c.Search(ctx, buyer.SearchArgs{Query: "tee", Kind: "goods", MaxPriceMinor: &maxTee})
	if err != nil || len(tees) == 0 {
		return fmt.Errorf("no tee under %s: %w", buyer.Money(maxTee), err)
	}
	for _, p := range tees[:min(3, len(tees))] {
		fmt.Printf("   %-14s %s  %s\n", p.ID, buyer.Money(*p.PriceMinor), p.Name)
	}

	fmt.Println("== Buy goods with a test card")
	s, err := c.CreateCheckout(ctx, uuid.NewString(), buyer.Item{ProductID: tees[0].ID, Quantity: 1})
	if err != nil {
		return err
	}
	total, err := s.Total()
	if err != nil {
		return err
	}
	token, err := c.Tokenize(ctx, s, approvedCard)
	if err != nil {
		return err
	}
	fmt.Printf("   session %s, total %s, provider %s\n", s.ID, buyer.Money(total), s.Capabilities.Payment.Handlers[0].PSP)
	done, err := c.Complete(ctx, s.ID, token, uuid.NewString())
	if err != nil {
		return err
	}
	if done.Order == nil || !done.PaymentResult.Approved {
		return fmt.Errorf("the card was not approved: %+v", done.PaymentResult)
	}
	fmt.Printf("   approved (code %s), order %s\n", done.PaymentResult.ResponseCode, done.Order.ID)

	fmt.Println("== Buy an NFT with a test wallet over x402")
	maxNFT := int64(2_000_000)
	nfts, err := c.Search(ctx, buyer.SearchArgs{Kind: "nft", MaxPriceBase: &maxNFT})
	if err != nil || len(nfts) == 0 {
		return fmt.Errorf("no NFT under %d base units: %w", maxNFT, err)
	}
	nft := nfts[0]
	wallet, err := buyer.NewWallet(os.Getenv("BUYER_WALLET_KEY"))
	if err != nil {
		return err
	}
	offer, err := c.Quote(ctx, nft)
	if err != nil {
		return err
	}
	fmt.Printf("   %s costs %s base units of USDC, paid to %s on %s\n", nft.ID, offer.Amount, offer.PayTo, offer.Network)
	if faucetRPC != "" {
		if err := buyer.Fund(ctx, faucetRPC, offer.Asset, wallet.Address(), fundedUSDC); err != nil {
			return err
		}
		fmt.Printf("   wallet %s funded with test USDC\n", wallet.Address())
	}
	payment, err := wallet.Sign(offer, time.Now().Add(time.Duration(offer.MaxTimeoutSeconds)*time.Second))
	if err != nil {
		return err
	}
	reply, err := c.Purchase(ctx, nft.ID, "", payment)
	if err != nil {
		return err
	}
	receipt, err := reply.Receipt()
	if err != nil {
		return err
	}
	fmt.Printf("   token %s minted to %s, order %s\n   settled in %s\n   minted in  %s\n", receipt.TokenID, receipt.DeliverTo, receipt.OrderID, receipt.SettleTx, receipt.MintTx)

	again, err := c.Purchase(ctx, nft.ID, "", payment)
	if err != nil {
		return err
	}
	if again.Status != reply.Status || string(again.Body) != string(reply.Body) {
		return errors.New("sending the same payment again did not return the stored receipt")
	}
	fmt.Println("   the same payment sent again returned the same receipt, with no second charge")
	fmt.Printf("== Done. Order pages: %s/v1/orders/%s and %s/v1/orders/%s\n", shopURL, done.Order.ID, shopURL, receipt.OrderID)
	return nil
}
