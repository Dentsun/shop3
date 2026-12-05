package x402

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

// abiString is the ABI encoding of a string return value: offset, length, padded bytes.
func abiString(s string) string {
	pad := (32 - len(s)%32) % 32
	return "0x" + strings.Repeat("0", 62) + "20" + strings.Repeat("0", 62) + hex2(len(s)) + common.Bytes2Hex([]byte(s)) + strings.Repeat("0", pad*2)
}

func hex2(n int) string { return fmt.Sprintf("%02x", n) }

// fakeChain answers the three calls LoadTerms makes. A nil name or version means the contract has no such function.
func fakeChain(t *testing.T, chainID string, name, version *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage   `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var result any
		switch req.Method {
		case "eth_chainId":
			result = chainID
		case "eth_call":
			var call struct {
				Data  string `json:"data"`
				Input string `json:"input"`
			}
			_ = json.Unmarshal(req.Params[0], &call)
			data := call.Data + call.Input
			switch {
			case strings.HasPrefix(data, "0x06fdde03") && name != nil:
				result = abiString(*name)
			case strings.HasPrefix(data, "0x54fd4d50") && version != nil:
				result = abiString(*version)
			default:
				result = "0x"
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
}

func ptr(s string) *string { return &s }

func TestLoadTerms_ReadsTheChainAndTheTokensDomain(t *testing.T) {
	srv := fakeChain(t, "0x7a69", ptr("USDC"), ptr("2"))
	defer srv.Close()
	asset, payTo := common.HexToAddress(vecAsset), common.HexToAddress(vecPayee)
	got, err := LoadTerms(context.Background(), srv.URL, asset, payTo)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Terms{ChainID: 31337, Asset: asset, PayTo: payTo, Name: "USDC", Version: "2"}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestLoadTerms_FailsWithoutATokenAtTheAddress(t *testing.T) {
	srv := fakeChain(t, "0x7a69", nil, nil)
	defer srv.Close()
	if _, err := LoadTerms(context.Background(), srv.URL, common.HexToAddress(vecAsset), common.HexToAddress(vecPayee)); err == nil {
		t.Fatal("want an error when name() has no answer")
	}
	srv2 := fakeChain(t, "0x7a69", ptr("USDC"), nil)
	defer srv2.Close()
	if _, err := LoadTerms(context.Background(), srv2.URL, common.HexToAddress(vecAsset), common.HexToAddress(vecPayee)); err == nil {
		t.Fatal("want an error when version() has no answer")
	}
}

func TestLoadTerms_ErrorsDoNotEchoTheURL(t *testing.T) {
	_, err := LoadTerms(context.Background(), "http://user:secret-key@127.0.0.1:1/", common.HexToAddress(vecAsset), common.HexToAddress(vecPayee))
	if err == nil || strings.Contains(err.Error(), "secret-key") {
		t.Fatalf("got %v", err)
	}
}
