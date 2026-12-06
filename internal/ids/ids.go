// Package ids makes the shop's prefixed identifiers.
package ids

import (
	"encoding/hex"
	"fmt"

	"github.com/google/uuid"
)

// New returns prefix and a UUIDv7 in 32 hex digits, so IDs sort by creation time.
func New(prefix string) (string, error) {
	u, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("%sid: %w", prefix, err)
	}
	return prefix + hex.EncodeToString(u[:]), nil
}
