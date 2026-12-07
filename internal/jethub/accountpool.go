package jethub

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"
)

// NewAccountID generates an account id of the shape {provider}-{8hex} and a
// credential ref {PROVIDER}_ACCOUNT_{HEX} matching the original plugin's
// naming (§1.5 ProviderAccountEntry.credentialRef).
func NewAccountID(provider string) (id, credentialRef string) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing is catastrophic; fall back to time-based uniqueness
		// rather than panicking (AGENTS.md: no panic).
		now := time.Now().UnixNano()
		b[0] = byte(now)
		b[1] = byte(now >> 8)
		b[2] = byte(now >> 16)
		b[3] = byte(now >> 24)
	}
	short := hex.EncodeToString(b[:])
	return provider + "-" + short, strings.ToUpper(provider) + "_ACCOUNT_" + strings.ToUpper(short)
}
