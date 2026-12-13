package security

import "encoding/hex"

func ValidTicketKey(raw string) bool {
	key, err := hex.DecodeString(raw)
	return err == nil && len(key) == 32
}
