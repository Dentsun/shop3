package x402

import (
	"context"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
)

var (
	nameSelector    = []byte{0x06, 0xfd, 0xde, 0x03} // name()
	versionSelector = []byte{0x54, 0xfd, 0x4d, 0x50} // version()
)

// LoadTerms reads the chain ID and the token's EIP-712 name and version from the chain at rpcURL. It is the only
// place the shop learns the domain, so a token that is not there stops the shop at start instead of making every
// payment fail. Errors name the step, never the URL, which may carry an API key.
func LoadTerms(ctx context.Context, rpcURL string, asset, payTo common.Address) (Terms, error) {
	client, err := ethclient.DialContext(ctx, rpcURL)
	if err != nil {
		return Terms{}, errors.New("x402: chain RPC URL is not usable")
	}
	defer client.Close()
	chainID, err := client.ChainID(ctx)
	if err != nil {
		return Terms{}, errors.New("x402: could not read the chain ID from the chain RPC")
	}
	name, err := callString(ctx, client, asset, nameSelector)
	if err != nil {
		return Terms{}, fmt.Errorf("x402: token %s: name(): %w", asset.Hex(), err)
	}
	version, err := callString(ctx, client, asset, versionSelector)
	if err != nil {
		return Terms{}, fmt.Errorf("x402: token %s: version(): %w", asset.Hex(), err)
	}
	return Terms{ChainID: chainID.Int64(), Asset: asset, PayTo: payTo, Name: name, Version: version}, nil
}

var stringArgs = func() abi.Arguments {
	t, err := abi.NewType("string", "", nil)
	if err != nil {
		panic(err)
	}
	return abi.Arguments{{Type: t}}
}()

func callString(ctx context.Context, client *ethclient.Client, to common.Address, selector []byte) (string, error) {
	out, err := client.CallContract(ctx, ethereum.CallMsg{To: &to, Data: selector}, nil)
	if err != nil {
		return "", errors.New("call failed")
	}
	if len(out) == 0 {
		return "", errors.New("no answer: is there a token at that address?")
	}
	vals, err := stringArgs.Unpack(out)
	if err != nil || len(vals) != 1 {
		return "", errors.New("answer is not a string")
	}
	s, _ := vals[0].(string)
	return s, nil
}
