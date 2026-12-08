//go:build e2e

package e2e

import (
	"crypto/ecdsa"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
)

var deployedLine = regexp.MustCompile(`(?m)^SHOP3_NFT_ADDRESS=(0x[0-9a-fA-F]{40})\r?$`)

// fundedWallet is a fresh key that Anvil gives 1 ETH, so the deploy script never sends from an account the stack uses.
func fundedWallet(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	address := crypto.PubkeyToAddress(key.PublicKey).Hex()
	if _, err := chainRPC("anvil_setBalance", address, "0xde0b6b3a7640000"); err != nil {
		t.Fatal(err)
	}
	return key, address
}

// runDeployScript runs scripts/deploy-shopnft.sh inside the Compose network, where Anvil is http://anvil:8545.
func runDeployScript(t *testing.T, key *ecdsa.PrivateKey, address, expectChainID string) (string, error) {
	t.Helper()
	project := os.Getenv("SHOP3_E2E_COMPOSE_PROJECT")
	if project == "" {
		project = "shop3" // the name in compose.yml, which make up uses
	}
	cmd := exec.Command("bash", "scripts/deploy-shopnft.sh")
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(),
		"SHOP3_DOCKER_NETWORK="+project+"_default",
		"SHOP3_CHAIN_RPC_URL=http://anvil:8545",
		"SHOP3_WALLET_KEY="+hex.EncodeToString(crypto.FromECDSA(key)),
		"SHOP3_WALLET_ADDRESS="+address,
		"SHOP3_PUBLIC_URL=http://localhost:8082/",
		"EXPECT_CHAIN_ID="+expectChainID,
	)
	out, err := cmd.CombinedOutput()
	if keyHex := hex.EncodeToString(crypto.FromECDSA(key)); strings.Contains(strings.ToLower(string(out)), keyHex) {
		t.Fatal("the deploy script printed the wallet key")
	}
	return string(out), err
}

func TestE2E_DeployShopNFT_OwnedByTheShopWallet(t *testing.T) {
	key, wallet := fundedWallet(t)
	out, err := runDeployScript(t, key, wallet, "31337")
	if err != nil {
		t.Fatalf("deploy script: %v\n%s", err, out)
	}
	m := deployedLine.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no SHOP3_NFT_ADDRESS line in the output:\n%s", out)
	}
	if got := wordAddr(chainCall(t, m[1], selOwner)); !strings.EqualFold(got, wallet) {
		t.Errorf("owner() = %s, want the wallet %s", got, wallet)
	}
	if got := abiString(t, chainCall(t, m[1], selName)); got != "Shop3 Receipt Stamp" {
		t.Errorf("name() = %q", got)
	}
	for _, want := range []string{"http://localhost:8082/v1/nfts/metadata/", "ETH"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output does not show %q:\n%s", want, out)
		}
	}
}

func TestE2E_DeployShopNFT_RefusesAnotherChainAndSendsNothing(t *testing.T) {
	key, wallet := fundedWallet(t)
	out, err := runDeployScript(t, key, wallet, "") // the default, Base Sepolia's 84532
	if err == nil {
		t.Fatalf("the script deployed to chain 31337 while expecting 84532:\n%s", out)
	}
	if !strings.Contains(out, "31337") || !strings.Contains(out, "84532") {
		t.Errorf("the refusal does not name both chains:\n%s", out)
	}
	raw, err := chainRPC("eth_getTransactionCount", wallet, "latest")
	if err != nil {
		t.Fatal(err)
	}
	var nonce string
	if err := json.Unmarshal(raw, &nonce); err != nil {
		t.Fatal(err)
	}
	if nonce != "0x0" {
		t.Errorf("the wallet sent %s transactions, want none", nonce)
	}
}
