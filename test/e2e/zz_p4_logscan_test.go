//go:build e2e

package e2e

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"testing"
)

// This file is named zz_ so its test runs after every other one, which is when the secrets they used are known.

// Anvil account 3: the shop wallet of the local stack, allowed in .gitleaks.toml.
const shopWalletKey = "0x7c852118294e51e653712a81e05800f419141751be58f605c371e15141b007a6" //nolint:gosec // Anvil's published development key

var tracked = struct {
	sync.Mutex
	secrets map[string]string // value -> what it is
}{secrets: map[string]string{
	// The shop's fixed development keys, and the test cards, which must never be logged either.
	e2eAdminKey:                             "the admin key",
	e2ePageKey:                              "the page key",
	e2eAPIKey:                               "the acquirer API key",
	shopWalletKey:                           "the shop wallet key",
	strings.TrimPrefix(shopWalletKey, "0x"): "the shop wallet key without its prefix",
	approvedPAN:                             "the approved test card number",
	cardDeclined:                            "the declined test card number",
}}

// track registers a secret a test used; P4 fails if it appears in a log line.
func track(what, secret string) {
	tracked.Lock()
	defer tracked.Unlock()
	tracked.secrets[secret] = what
}

// trackPayment registers a PAYMENT-SIGNATURE header, and the signature inside it, which is what a log line would more
// likely carry.
func trackPayment(t *testing.T, header string) {
	t.Helper()
	track("a PAYMENT-SIGNATURE header", header)
	raw, err := base64.StdEncoding.DecodeString(header)
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Payload struct {
			Signature string `json:"signature"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || len(p.Payload.Signature) < 130 {
		t.Fatalf("payment %s: %v", raw, err)
	}
	track("a payment signature", p.Payload.Signature)
	track("a payment signature", strings.TrimPrefix(p.Payload.Signature, "0x"))
}

// leaks names what each secret found in logs is, never the secret itself, so a failure does not print it.
func leaks(logs string, secrets map[string]string) []string {
	found := map[string]bool{}
	for secret, what := range secrets {
		if secret != "" && strings.Contains(logs, secret) {
			found[what] = true
		}
	}
	out := make([]string, 0, len(found))
	for what := range found {
		out = append(out, what)
	}
	sort.Strings(out)
	return out
}

func TestP4_ScannerFindsASecretAndNamesItWithoutPrintingIt(t *testing.T) {
	logs := `{"msg":"fine"}` + "\n" + `{"msg":"oops","token":"tok_abc123"}`
	got := leaks(logs, map[string]string{"tok_abc123": "a payment token", "other": "another secret"})
	if len(got) != 1 || got[0] != "a payment token" {
		t.Fatalf("leaks = %v", got)
	}
	if len(leaks(`{"msg":"fine"}`, map[string]string{"tok_abc123": "a payment token"})) != 0 {
		t.Fatal("a clean log was flagged")
	}
}

// composeLogs returns the logs of the shop, Postgres and the deploy step of one Compose project. Anvil's are left out: it
// prints its own published development keys at start, by design.
func composeLogs(t *testing.T, project string) string {
	t.Helper()
	out, err := exec.Command("docker", "compose", "-f", "../../deploy/compose/compose.yml", "-p", project, "logs", "--no-color", "shop", "postgres", "contracts-deploy").CombinedOutput() //nolint:gosec // fixed arguments; the project name is the Makefile's
	if err != nil {
		t.Fatalf("read the Compose logs: %v (%d bytes of output not shown)", err, len(out))
	}
	logs := string(out)
	if !strings.Contains(logs, "shop3 listening") {
		t.Fatal("the scan did not see the shop's log, so it proves nothing")
	}
	return logs
}

// issuedCardSecretFile names the file the cross-app UI journey writes the card it issued to, owner-only (ADR 0039).
const issuedCardSecretFile = "SHOP3_UI_SECRET_FILE" //nolint:gosec // the name of a variable, not a credential

// trackIssuedCard adds the card number from SHOP3_UI_SECRET_FILE to what the scan looks for. A variable that is set but
// names an unreadable file fails the test: the run asked for the card to be covered, so skipping it would be silent.
func trackIssuedCard(t *testing.T) {
	t.Helper()
	path := os.Getenv(issuedCardSecretFile)
	if path == "" {
		return
	}
	card, err := readIssuedCard(path)
	if err != nil {
		t.Fatalf("%s: %v", issuedCardSecretFile, err)
	}
	track("the issued card number", card)
}

// TestP4_LogScan_CoversIssuedCard: the card number in SHOP3_UI_SECRET_FILE joins what the scan searches for, so a copy
// of it planted in a log line fails the scan, and a clean log does not.
func TestP4_LogScan_CoversIssuedCard(t *testing.T) {
	t.Setenv(issuedCardSecretFile, writeSecret(t, 0o600, fixtureCard+"\n"))
	t.Cleanup(func() {
		tracked.Lock()
		defer tracked.Unlock()
		delete(tracked.secrets, fixtureCard)
	})
	trackIssuedCard(t)

	tracked.Lock()
	secrets := map[string]string{}
	for secret, what := range tracked.secrets {
		secrets[secret] = what
	}
	tracked.Unlock()
	if got := leaks(`{"msg":"fine"}`, secrets); len(got) != 0 {
		t.Fatalf("a clean log was flagged: %v", got)
	}
	planted := `{"msg":"oops","body":"number=` + fixtureCard + `"}`
	if got := leaks(planted, secrets); len(got) != 1 || got[0] != "the issued card number" {
		t.Fatalf("leaks = %v, want the issued card number", got)
	}
}

// TestP4_NoPaymentTokenSignatureOrKeyInTheComposeLogs scans the logs of the shop, Postgres and the deploy step.
// `make test-e2e` sets SHOP3_E2E_COMPOSE_PROJECT; a run against another stack skips it.
func TestP4_NoPaymentTokenSignatureOrKeyInTheComposeLogs(t *testing.T) {
	project := os.Getenv("SHOP3_E2E_COMPOSE_PROJECT")
	if project == "" {
		t.Skip("SHOP3_E2E_COMPOSE_PROJECT is not set: run the scan through make test-e2e")
	}
	trackIssuedCard(t)
	logs := composeLogs(t, project)
	tracked.Lock()
	defer tracked.Unlock()
	var tokens, signatures int
	for _, what := range tracked.secrets {
		if strings.Contains(what, "payment token") {
			tokens++
		}
		if strings.Contains(what, "payment signature") {
			signatures++
		}
	}
	// With an external token the x402 tests skip, so no signature is ever tracked.
	needSignatures := os.Getenv("SHOP3_TOKEN_ADDRESS") == ""
	if tokens == 0 || (needSignatures && signatures == 0) {
		t.Fatalf("%d payment tokens and %d payment signatures tracked: the tests that make payments did not run", tokens, signatures)
	}
	if found := leaks(logs, tracked.secrets); len(found) != 0 {
		t.Fatalf("these appear in the logs of the run: %s", strings.Join(found, ", "))
	}
}

// TestP4_CrossAppRun_ShopLogsHoldNoIssuedCard scans the logs of the shop the cross-app journey bought from, for the card
// that run issued. The other scan needs the payments of the whole suite, which a journey run does not make, so this one
// stands alone: `make test-cross-app` runs it after the journey. Both variables must be set.
func TestP4_CrossAppRun_ShopLogsHoldNoIssuedCard(t *testing.T) {
	project := os.Getenv("SHOP3_E2E_COMPOSE_PROJECT")
	if project == "" || os.Getenv(issuedCardSecretFile) == "" {
		t.Skip("SHOP3_E2E_COMPOSE_PROJECT and SHOP3_UI_SECRET_FILE are not both set: run it through make test-cross-app")
	}
	trackIssuedCard(t)
	tracked.Lock()
	defer tracked.Unlock()
	if found := leaks(composeLogs(t, project), tracked.secrets); len(found) != 0 {
		t.Fatalf("these appear in the logs of the journey: %s", strings.Join(found, ", "))
	}
}
