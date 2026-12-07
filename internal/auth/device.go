package auth

import (
	"crypto/rand"
	"fmt"
	"strings"
)

// Device authorization grant codes (RFC 8628, S4 §6.1).
//
// The device code is 32 random bytes (256 bits) and is known only to the
// polling client. The user code is what a person types in the browser: 8
// characters from a 20-letter alphabet without vowels and look-alikes
// (RFC 8628 §6.1), about 34.5 bits, shown as XXXX-XXXX. Its brute-force
// resistance comes from its short life, single use and the rate limit on
// approvals, not from its length alone. Both are stored only as HashToken
// digests.
const (
	// UserCodeAlphabet is the user-code character set: consonants only, so
	// a code never spells a word and is easy to read aloud.
	UserCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"
	// UserCodeLength is the number of significant user-code characters.
	UserCodeLength = 8
	// deviceCodeBytes is the entropy of a device code.
	deviceCodeBytes = 32
)

// NewDeviceCode returns a fresh device code (unpadded base64url).
func NewDeviceCode() (string, error) {
	return RandomToken(deviceCodeBytes)
}

// NewUserCode returns a fresh user code formatted as XXXX-XXXX.
func NewUserCode() (string, error) {
	alphabet := len(UserCodeAlphabet)
	// The largest multiple of the alphabet size below 256: bytes at or above
	// it are rejected so every character is equally likely.
	limit := 256 - 256%alphabet
	out := make([]byte, 0, UserCodeLength)
	buf := make([]byte, 16)
	for len(out) < UserCodeLength {
		if _, err := rand.Read(buf); err != nil {
			return "", fmt.Errorf("generate user code: %w", err)
		}
		for _, b := range buf {
			if int(b) >= limit || len(out) == UserCodeLength {
				continue
			}
			out = append(out, UserCodeAlphabet[int(b)%alphabet])
		}
	}
	half := UserCodeLength / 2
	return string(out[:half]) + "-" + string(out[half:]), nil
}

// NormalizeUserCode upper-cases a typed user code and drops dashes and
// spaces. It returns "" when the result is not a well-formed code, so a
// malformed value never reaches the lookup.
func NormalizeUserCode(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(raw) {
		switch {
		case r == '-' || r == ' ':
			continue
		case strings.ContainsRune(UserCodeAlphabet, r):
			b.WriteRune(r)
		default:
			return ""
		}
	}
	if b.Len() != UserCodeLength {
		return ""
	}
	return b.String()
}
