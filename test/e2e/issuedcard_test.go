package e2e

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// No build tag, so `make test` runs these: the reader needs no stack.

var cardNumber = regexp.MustCompile(`^[0-9]{13,19}$`)

// readIssuedCard returns the card number the cross-app UI journey wrote to path (SHOP3_UI_SECRET_FILE). The file must be
// owner-only because it holds a card number; an error never quotes what the file held.
//
// shortcut: Windows does not keep Unix permission bits (Go reports only the read-only bit there), so the mode check
// runs elsewhere only; add an ACL check if the journey ever runs on a shared Windows machine.
func readIssuedCard(path string) (string, error) {
	info, err := os.Stat(path) //nolint:gosec // the path is the operator's own SHOP3_UI_SECRET_FILE
	if err != nil {
		return "", fmt.Errorf("the secret file: %w", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("the secret file %s has mode %04o, it must be 0600", path, info.Mode().Perm())
	}
	raw, err := os.ReadFile(path) //nolint:gosec // the path is the operator's own SHOP3_UI_SECRET_FILE
	if err != nil {
		return "", fmt.Errorf("the secret file: %w", err)
	}
	card := strings.TrimSpace(string(raw))
	if card == "" {
		return "", errors.New("the secret file is empty")
	}
	if !cardNumber.MatchString(card) {
		return "", errors.New("the secret file does not hold a card number (13 to 19 digits)")
	}
	return card, nil
}

// A made-up test number, not an issued one.
const fixtureCard = "5555444433332222"

func writeSecret(t *testing.T, mode os.FileMode, content string) string {
	t.Helper()
	path := t.TempDir() + "/card"
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil { // WriteFile's mode is cut by the umask
		t.Fatal(err)
	}
	return path
}

func TestReadIssuedCard_ReadsAnOwnerOnlyFile(t *testing.T) {
	got, err := readIssuedCard(writeSecret(t, 0o600, fixtureCard+"\n"))
	if err != nil || got != fixtureCard {
		t.Fatalf("got %q, %v; want the card without its newline", got, err)
	}
}

func TestReadIssuedCard_RefusesAMissingFile(t *testing.T) {
	if _, err := readIssuedCard(t.TempDir() + "/nothing"); err == nil {
		t.Fatal("a missing file was accepted")
	}
}

func TestReadIssuedCard_RefusesAnEmptyFile(t *testing.T) {
	for _, content := range []string{"", " \n\t\n"} {
		if _, err := readIssuedCard(writeSecret(t, 0o600, content)); err == nil {
			t.Fatalf("%q was accepted", content)
		}
	}
}

func TestReadIssuedCard_RefusesAFileOthersCanRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps no Unix permission bits")
	}
	for _, mode := range []os.FileMode{0o644, 0o640, 0o604} {
		if _, err := readIssuedCard(writeSecret(t, mode, fixtureCard)); err == nil {
			t.Fatalf("mode %04o was accepted", mode)
		}
	}
}

func TestReadIssuedCard_RefusesWhatIsNotACardNumberWithoutQuotingIt(t *testing.T) {
	_, err := readIssuedCard(writeSecret(t, 0o600, "hunter2-not-a-card"))
	if err == nil {
		t.Fatal("text was accepted as a card number")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("the error quotes the file: %v", err)
	}
}
