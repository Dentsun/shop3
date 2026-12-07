package contracts_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// closeDayLine is the line `drizzlectl close-day` prints for each date it closes.
var closeDayLine = regexp.MustCompile(`(?m)^business_date (\d{4}-\d{2}-\d{2}) status (\S+)`)

// parseCloseDay returns the business date and batch status of the last date a close-day run closed.
func parseCloseDay(out string) (date, status string, err error) {
	m := closeDayLine.FindAllStringSubmatch(out, -1)
	if len(m) == 0 {
		return "", "", errors.New("close-day printed no business_date line")
	}
	last := m[len(m)-1]
	return last[1], last[2], nil
}

// clearingKindsOf counts the record lines of one lifecycle in a clearing file, by kind. A record line carries a card
// number, so neither the lines nor a decoding error quote the file.
func clearingKindsOf(file []byte, lifecycle string) (map[string]int, error) {
	kinds := map[string]int{}
	for i, line := range bytes.Split(file, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var rec struct {
			Type        string `json:"type"`
			LifecycleID string `json:"lifecycle_id"`
			Kind        string `json:"kind"`
		}
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil, fmt.Errorf("clearing file line %d is not JSON", i+1)
		}
		if rec.Type == "record" && rec.LifecycleID == lifecycle {
			kinds[rec.Kind]++
		}
	}
	return kinds, nil
}

// A fixture in network-sim's clearing-file shape. The card number is a made-up test value.
const clearingFixture = `{"type":"header","file_id":"f1","business_date":"2026-12-07","version":1}
{"type":"record","seq":1,"lifecycle_id":"202612070000001","kind":"purchase","pan":"4000000000000002","amount_minor":3500,"final":true}
{"type":"record","seq":2,"lifecycle_id":"202612070000002","kind":"purchase","pan":"4000000000000002","amount_minor":900,"final":true}
{"type":"record","seq":3,"lifecycle_id":"202612070000001","kind":"refund","pan":"4000000000000002","amount_minor":3500,"final":false}
{"type":"trailer","record_count":3}
`

func TestClearingKindsOf_CountsOneLifecycleByKind(t *testing.T) {
	got, err := clearingKindsOf([]byte(clearingFixture), "202612070000001")
	if err != nil {
		t.Fatal(err)
	}
	if got["purchase"] != 1 || got["refund"] != 1 || len(got) != 2 {
		t.Fatalf("lifecycle 1: %v, want one purchase and one refund", got)
	}
	if got, _ := clearingKindsOf([]byte(clearingFixture), "202612079999999"); len(got) != 0 {
		t.Fatalf("an absent lifecycle: %v, want none", got)
	}
}

func TestClearingKindsOf_IgnoresHeaderAndTrailerLines(t *testing.T) {
	file := `{"type":"header","lifecycle_id":"L","kind":"purchase"}` + "\n" + `{"type":"trailer","lifecycle_id":"L","kind":"purchase"}` + "\n"
	if got, err := clearingKindsOf([]byte(file), "L"); err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v; only record lines count", got, err)
	}
}

func TestClearingKindsOf_RefusesAFileItCannotRead(t *testing.T) {
	// The error must not quote the line: a record line carries a card number.
	_, err := clearingKindsOf([]byte("{\"type\":\"record\",\"pan\":\"4000000000000002\"\n"), "L")
	if err == nil {
		t.Fatal("a broken line was accepted")
	}
	if strings.Contains(err.Error(), "4000000000000002") {
		t.Fatalf("the error quotes the card number: %s", err)
	}
}

func TestParseCloseDay_ReadsTheDateAndStatus(t *testing.T) {
	for _, tc := range []struct {
		out, date, status string
	}{
		{"business_date 2026-12-07 status settled records 4 net 3500\n", "2026-12-07", "settled"},
		{"noise\nbusiness_date 2026-12-08 status receivable records 1 net -3500\n", "2026-12-08", "receivable"},
		{"business_date 2026-12-09 status blocked records 2 net 700 block_reason liquidity_shortfall\n", "2026-12-09", "blocked"},
	} {
		date, status, err := parseCloseDay(tc.out)
		if err != nil || date != tc.date || status != tc.status {
			t.Errorf("%q: got %q %q %v, want %q %q", tc.out, date, status, err, tc.date, tc.status)
		}
	}
	if _, _, err := parseCloseDay("closed\n"); err == nil {
		t.Error("an output without the business_date line was accepted")
	}
}
